package worker

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/L3DigitalNet/rexec/internal/config"
)

// Request is one convergence request: the complete exact environment a single
// invocation needs (SPEC-8T82 IR-003).
//
// It is immutable once built, which is what makes a retry after interruption
// safe: the recovery path replays the same request and each identity either
// finds its receipt or converges again (§12.2).
type Request struct {
	Schema         string     `json:"schema"`
	ProtocolSchema string     `json:"protocol_schema"`
	StoreSchema    string     `json:"store_schema"`
	ReceiptSchema  string     `json:"receipt_schema"`
	LayoutSchema   string     `json:"layout_schema"`
	MiseVersion    string     `json:"mise_version"`
	Platform       string     `json:"platform"`
	RequestID      string     `json:"request_id"`
	Workspace      string     `json:"workspace"`
	Identities     []Identity `json:"identities"`
}

// Entry statuses in a convergence result.
const (
	StatusWarm      = "warm"
	StatusInstalled = "installed"
	StatusFailed    = "failed"
)

// Entry is one declaration's outcome.
type Entry struct {
	Canonical   string `json:"canonical"`
	Digest      string `json:"digest"`
	Status      string `json:"status"`
	Mechanism   string `json:"mechanism,omitempty"`
	Evidence    string `json:"evidence,omitempty"`
	Reason      Reason `json:"reason,omitempty"`
	InstallPath string `json:"install_path,omitempty"`
	BinPath     string `json:"bin_path,omitempty"`
}

// Result is the per-declaration outcome of one request.
//
// It is returned even when convergence fails. Partial success is real state:
// receipts published before a later identity timed out remain valid and must be
// reported, because the retry that follows only has to converge what is left
// (plan R-006, D-003).
type Result struct {
	Schema    string  `json:"schema"`
	RequestID string  `json:"request_id"`
	Entries   []Entry `json:"entries"`
}

// Succeeded reports whether every declaration is active.
func (r Result) Succeeded() bool {
	for _, e := range r.Entries {
		if e.Status == StatusFailed {
			return false
		}
	}
	return true
}

// NewRequest builds the immutable request for a validated tool set on a
// validated worker.
//
// Compatibility must already have passed [Compatibility.Validate]; this
// function re-reads the worker's reported platform and pin into the request so
// that the identities carry the environment they were resolved for.
func NewRequest(c Compatibility, tools []config.Tool, workspace, requestID string) (Request, error) {
	if _, err := c.Layout.WorkspacePath(workspace); err != nil {
		return Request{}, err
	}
	if requestID == "" {
		return Request{}, failf(ReasonRequestInvalid, "converge", "", "request id is required for correlation")
	}
	ids := make([]Identity, 0, len(tools))
	byRef := make(map[string]Identity, len(tools))
	for _, t := range tools {
		id := IdentityFor(t, c.Platform)
		ids = append(ids, id)
		byRef[t.Canonical()] = id
	}
	for n, t := range tools {
		if !t.IsGitPipx() {
			continue
		}
		py, pyOK := byRef[t.PythonRef]
		uv, uvOK := byRef[t.UVRef]
		if !pyOK || !uvOK || py.Backend != config.BackendCore || py.Name != "python" || uv.Name != "astral-sh/uv" {
			return Request{}, failf(ReasonRequestInvalid, "converge", t.Canonical(), "Git runtime identities are absent or invalid")
		}
		ids[n].PythonDigest = py.Digest()
		ids[n].UVDigest = uv.Digest()
	}
	// Sorting by digest makes the request, its result and every golden fixture
	// independent of declaration order in the configuration file.
	sort.Slice(ids, func(i, j int) bool {
		if (ids[i].Installer == "uv") != (ids[j].Installer == "uv") {
			return ids[i].Installer != "uv"
		}
		return ids[i].Digest() < ids[j].Digest()
	})
	return Request{
		Schema:         RequestSchema,
		ProtocolSchema: ProtocolSchema,
		StoreSchema:    StoreSchema,
		ReceiptSchema:  ReceiptSchema,
		LayoutSchema:   LayoutSchema,
		MiseVersion:    c.MiseVersion,
		Platform:       c.Platform,
		RequestID:      requestID,
		Workspace:      workspace,
		Identities:     ids,
	}, nil
}

// Converger executes requests against one worker.
type Converger struct {
	Transport Transport
	Layout    Layout
	Params    ConvergeParams

	// Now supplies receipt publication times; a nil Now uses the wall clock.
	Now func() time.Time
}

func (c *Converger) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Converger) params() ConvergeParams {
	if c.Params.DeadlineSeconds <= 0 {
		return DefaultConvergeParams()
	}
	return c.Params
}

// Warm resolves already published receipts for a request without mutating
// anything and without taking the worker lock.
//
// A receipt that fails validation is treated exactly like an absent one: the
// map simply omits it, so a tampered or foreign-schema receipt causes a cold
// reconvergence rather than an activation (FR-008, ERR-007). The rejection
// reason is still returned per digest for diagnostics.
func (c *Converger) Warm(ctx context.Context, req Request) (map[string]Receipt, map[string]Reason, error) {
	found, rejected, _, err := c.warmDetailed(ctx, req)
	return found, rejected, err
}

// warmDetailed also keeps the exact bytes of each observed receipt for the
// cold transaction's under-lock compare-and-swap. A rejected receipt can be
// replaced only if no other caller has published a different generation.
func (c *Converger) warmDetailed(ctx context.Context, req Request) (map[string]Receipt, map[string]Reason, map[string]string, error) {
	digests := make([]string, 0, len(req.Identities))
	byDigest := make(map[string]Identity, len(req.Identities))
	for _, id := range req.Identities {
		d := id.Digest()
		digests = append(digests, d)
		byDigest[d] = id
	}
	found := make(map[string]Receipt, len(digests))
	rejected := make(map[string]Reason)
	snapshots := make(map[string]string)
	if len(digests) == 0 {
		return found, rejected, snapshots, nil
	}

	var stdout strings.Builder
	code, err := c.Transport.Run(ctx, Op{
		Name:   "warm",
		Argv:   WarmArgv(c.Layout, digests),
		Stdout: &stdout,
		Stderr: io.Discard,
	})
	if err != nil {
		return nil, nil, nil, transportFailure("warm", "", err)
	}
	if code != statusOK {
		return nil, nil, nil, failf(ReasonProtocolMalformed, "warm", "", "receipt lookup exited %d", code)
	}

	for line := range strings.SplitSeq(stdout.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, markerBroken); ok {
			digest, payload, split := strings.Cut(rest, " ")
			id, known := byDigest[digest]
			if !split || !known {
				return nil, nil, nil, failf(ReasonProtocolMalformed, "warm", "", "receipt lookup returned an unrequested digest")
			}
			if len(payload) > maxProtocolLine {
				return nil, nil, nil, failf(ReasonProtocolMalformed, "warm", "", "receipt payload exceeds protocol bound")
			}
			snapshots[digest] = payload
			receipt, decodeErr := decodeReceiptPayload(payload)
			if decodeErr != nil {
				rejected[digest] = ReasonOf(decodeErr)
				continue
			}
			if validateErr := receipt.Validate(id); validateErr != nil {
				rejected[digest] = ReasonOf(validateErr)
				continue
			}
			rejected[digest] = ReasonInstallFailed
			continue
		}
		rest, ok := strings.CutPrefix(line, markerReceipt)
		if !ok {
			// The grammar is closed: a lookup answers each digest with exactly one
			// receipt or absent marker. Anything else means this is not the
			// operation's own output, so it is refused rather than skipped.
			if strings.TrimSpace(line) == "" || strings.HasPrefix(line, markerAbsent) {
				continue
			}
			return nil, nil, nil, failf(ReasonProtocolMalformed, "warm", "", "receipt lookup returned an unrecognized response line")
		}
		digest, payload, split := strings.Cut(rest, " ")
		id, known := byDigest[digest]
		if !split || !known {
			return nil, nil, nil, failf(ReasonProtocolMalformed, "warm", "", "receipt lookup returned an unrequested digest")
		}
		if len(payload) > maxProtocolLine {
			return nil, nil, nil, failf(ReasonProtocolMalformed, "warm", "", "receipt payload exceeds protocol bound")
		}
		snapshots[digest] = payload
		receipt, decodeErr := decodeReceiptPayload(payload)
		if decodeErr != nil {
			rejected[digest] = ReasonOf(decodeErr)
			continue
		}
		if validateErr := receipt.Validate(id); validateErr != nil {
			rejected[digest] = ReasonOf(validateErr)
			continue
		}
		found[digest] = receipt
	}
	if err := c.validateActivationBins(ctx, req, found, rejected); err != nil {
		return nil, nil, nil, err
	}
	for _, id := range req.Identities {
		if id.Installer != "uv" {
			continue
		}
		receipt, ok := found[id.Digest()]
		if !ok {
			continue
		}
		_, pyOK := found[id.PythonDigest]
		_, uvOK := found[id.UVDigest]
		if !pyOK || !uvOK || !c.validateGitWarm(ctx, id, receipt) {
			delete(found, id.Digest())
			rejected[id.Digest()] = ReasonInstallFailed
		}
	}
	return found, rejected, snapshots, nil
}

func (c *Converger) validateActivationBins(ctx context.Context, req Request, found map[string]Receipt, rejected map[string]Reason) error {
	var paths, digests []string
	for _, id := range req.Identities {
		digest := id.Digest()
		if receipt, ok := found[digest]; ok && receipt.HasBin {
			paths = append(paths, c.entryFor(id, receipt, StatusWarm).BinPath)
			digests = append(digests, digest)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	check := func(paths []string) (bool, error) {
		code, err := c.Transport.Run(ctx, Op{
			Name: "activation-bins-validate", Argv: activationBinsArgv(paths),
			Stdout: io.Discard, Stderr: io.Discard,
		})
		if err != nil {
			return false, transportFailure("warm", "", err)
		}
		return code == statusOK, nil
	}
	healthy, err := check(paths)
	if err != nil || healthy {
		return err
	}
	for i, bin := range paths {
		healthy, err := check([]string{bin})
		if err != nil {
			return err
		}
		if !healthy {
			delete(found, digests[i])
			rejected[digests[i]] = ReasonInstallFailed
		}
	}
	return nil
}

// Converge activates the complete declared environment, installing only what is
// not already valid.
//
// Cold transactions run one identity at a time. That is not a concurrency
// limitation but the contract: the worker holds one advisory mutation lock, so
// issuing several cold transactions at once would only queue them remotely
// while multiplying the channels that can be lost mid-transaction (FR-006,
// D-004).
func (c *Converger) Converge(ctx context.Context, req Request) (Result, error) {
	return c.converge(ctx, req, false)
}

// Repair repairs rejected existing identities through the same locked
// transactions as Converge. Absent identities are omitted from the result and
// never installed; the complete request retains Git runtime dependency context.
func (c *Converger) Repair(ctx context.Context, req Request) (Result, error) {
	return c.converge(ctx, req, true)
}

func (c *Converger) converge(ctx context.Context, req Request, repairOnly bool) (Result, error) {
	result := Result{Schema: ResultSchema, RequestID: req.RequestID}
	warm, rejected, snapshots, err := c.warmDetailed(ctx, req)
	if err != nil {
		return result, err
	}

	var firstErr error
	for _, id := range req.Identities {
		digest := id.Digest()
		for staleRetries := 0; ; staleRetries++ {
			if receipt, ok := warm[digest]; ok {
				result.Entries = append(result.Entries, c.entryFor(id, receipt, StatusWarm))
				break
			}
			// A stale repair snapshot may become absent on the retry. Keep the
			// repair boundary on every fresh observation, never install a missing
			// identity just because its earlier receipt was damaged.
			if repairOnly && rejected[digest] == "" {
				break
			}
			receipt, wasWarm, coldErr := c.cold(ctx, req, id, rejected[digest] != "", snapshots[digest])
			if errors.Is(coldErr, errStaleReceipt) && staleRetries < 3 {
				// A competing caller changed the receipt while this cold transaction
				// waited for the lock. Refresh authority instead of deleting its tree.
				warm, rejected, snapshots, err = c.warmDetailed(ctx, req)
				if err != nil {
					coldErr = err
				} else {
					continue
				}
			}
			if errors.Is(coldErr, errStaleReceipt) {
				coldErr = failf(ReasonReceiptMismatch, "converge", id.Canonical(), "receipt changed during repeated convergence")
			}
			if coldErr != nil {
				entry := Entry{Canonical: id.Canonical(), Digest: digest, Status: StatusFailed, Reason: ReasonOf(coldErr)}
				result.Entries = append(result.Entries, entry)
				if firstErr == nil {
					firstErr = coldErr
				}
				break
			}
			status := StatusInstalled
			if wasWarm {
				status = StatusWarm
			}
			result.Entries = append(result.Entries, c.entryFor(id, receipt, status))
			break
		}
	}
	return result, firstErr
}

func (c *Converger) entryFor(id Identity, receipt Receipt, status string) Entry {
	digest := id.Digest()
	entry := Entry{
		Canonical: id.Canonical(),
		Digest:    digest,
		Status:    status,
		Mechanism: receipt.Mechanism,
		Evidence:  receipt.Evidence,
	}
	// ToolPath cannot fail here: the digest is this client's own hex output.
	root, _ := c.Layout.ToolPath(digest)
	entry.InstallPath = path.Join(root, receipt.InstallRelPath)
	if receipt.HasBin {
		entry.BinPath = path.Join(entry.InstallPath, "bin")
	}
	return entry
}

// coldSession holds the state one transaction accumulates while its output is
// still streaming.
type coldSession struct {
	evidence        []string
	installRel      string
	hasBin          bool
	statuses        []string
	lock            []string
	receipt         string
	authorErr       error
	gitLauncherHash string
}

var errStaleReceipt = errors.New("receipt changed while waiting for worker lock")

// cold runs one identity's bounded transaction and returns its published
// receipt.
//
// The stdin/stdout handshake is the reason this is not a fire-and-forget
// command. The worker cannot author a receipt: pinned mise leaves no on-disk
// verification evidence, so the client must see the install's captured debug
// markers, decide what may honestly be claimed, and only then hand back receipt
// bytes. The remote process holds the lock across that exchange, which keeps
// "validate, then publish atomically" a single locked transaction rather than
// two racing operations.
func (c *Converger) cold(ctx context.Context, req Request, id Identity, replace bool, snapshot string) (receipt Receipt, wasWarm bool, err error) {
	tool := id.Canonical()
	argv, err := ConvergeArgv(c.Layout, id, c.params(), replace, snapshot)
	if err != nil {
		return Receipt{}, false, err
	}
	cfg, err := MiseConfig(id)
	if err != nil {
		return Receipt{}, false, err
	}

	// The client-side deadline is a backstop behind the worker's own watchdog:
	// if the channel wedges without dying, the local context still bounds this
	// identity (D-003).
	p := c.params()
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.DeadlineSeconds+p.GraceSeconds+coldGraceSlack)*time.Second)
	defer cancel()

	// Stdin is an OS pipe rather than an in-process one, and the distinction is
	// load-bearing. os/exec hands a *os.File straight to the child, but for any
	// other reader it starts a copier goroutine that Wait then waits for — and
	// that copier would still be blocked on this side of the handshake when the
	// transaction exits, deadlocking every failure path. The kernel pipe also
	// gives the request line a buffer, so writing it never depends on the remote
	// end having reached its read yet.
	//
	// The write end stays open until the transport returns, and that is a
	// contract with convergeScript in protocol.go, not tidiness: the transaction
	// treats end-of-input before the receipt reply as a lost client and
	// terminates itself, so closing this early would abort a healthy install.
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return Receipt{}, false, failf(ReasonProtocolMalformed, "converge", tool, "the request channel could not be created")
	}
	defer func() {
		_ = stdinR.Close()
		_ = stdinW.Close()
	}()
	stdoutR, stdoutW := io.Pipe()

	sessionCh := make(chan *coldSession, 1)
	go func() { sessionCh <- c.exchange(stdinW, stdoutR, cfg, req, id) }()

	code, runErr := c.Transport.Run(ctx, Op{
		Name:   "converge",
		Argv:   argv,
		Stdin:  stdinR,
		Stdout: stdoutW,
		Stderr: io.Discard,
	})
	// Closing the response pipe is what ends the exchange: the scanner drains
	// what the transaction already wrote and then sees EOF, so a transaction
	// that died mid-handshake still yields whatever it managed to report.
	_ = stdoutW.Close()
	session := <-sessionCh

	if runErr != nil {
		return Receipt{}, false, transportFailure("converge", tool, runErr)
	}
	published, interpretErr := c.interpret(session, id, code)
	return published, session.reportedWarm(), interpretErr
}

// reportedWarm reports whether the transaction resolved the identity from an
// existing receipt instead of installing it.
func (s *coldSession) reportedWarm() bool {
	return slices.Contains(s.statuses, StatusWarm)
}

// coldGraceSlack is the extra time the client allows beyond the worker's own
// deadline plus kill grace, so that a worker that terminates on schedule
// reports its classified timeout instead of losing the race to the local
// context.
const coldGraceSlack = 30

// exchange drives the protocol conversation for one transaction.
func (c *Converger) exchange(stdin io.Writer, stdout io.Reader, cfg []byte, req Request, id Identity) *coldSession {
	s := &coldSession{}
	// The configuration line is written before anything is read: the script
	// consumes it before taking the lock.
	if _, err := stdin.Write([]byte(base64.StdEncoding.EncodeToString(cfg) + "\n")); err != nil {
		s.authorErr = failf(ReasonTransportLost, "converge", id.Canonical(), "worker closed the request channel")
		return s
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxProtocolLine)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, evidenceCollectionMarker):
			s.evidence = append(s.evidence, line)
		case strings.HasPrefix(line, markerStatus):
			s.statuses = append(s.statuses, strings.TrimPrefix(line, markerStatus))
		case strings.HasPrefix(line, markerInstall):
			s.readInstall(strings.TrimPrefix(line, markerInstall))
		case strings.HasPrefix(line, markerReceipt):
			_, payload, _ := strings.Cut(strings.TrimPrefix(line, markerReceipt), " ")
			s.receipt = payload
		case strings.HasPrefix(line, markerLock):
			// The transaction reports its lock wait so a caller can show that it
			// is queued behind another mutation rather than hung (FR-006).
			s.lock = append(s.lock, strings.TrimPrefix(line, markerLock))
		case strings.HasPrefix(line, markerGitLauncher):
			s.gitLauncherHash = strings.TrimPrefix(line, markerGitLauncher)
		case strings.HasPrefix(line, markerReady):
			c.answerReady(s, stdin, req, id)
		}
	}
	return s
}

// maxProtocolLine bounds one protocol line. A base64 receipt is a few kilobytes;
// the bound exists so a wedged or hostile stream cannot grow this client's
// memory without limit.
const maxProtocolLine = 1 << 20

func (s *coldSession) readInstall(rest string) {
	encoded, hasBin, ok := strings.Cut(rest, " ")
	if !ok {
		return
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return
	}
	s.installRel = string(decoded)
	s.hasBin = hasBin == "true"
}

// answerReady is the fail-closed decision point: either the captured evidence
// supports a mechanism this declaration may claim and a receipt is authored, or
// the client tells the worker to abort and nothing is ever published.
func (c *Converger) answerReady(s *coldSession, stdin io.Writer, req Request, id Identity) {
	if id.Installer == "uv" {
		decoded, err := hex.DecodeString(s.gitLauncherHash)
		if err != nil || len(decoded) != 32 || strings.ToLower(s.gitLauncherHash) != s.gitLauncherHash {
			s.authorErr = failf(ReasonVerificationUnobserved, "converge", id.Canonical(), "Git launcher digest was not observed")
			_, _ = io.WriteString(stdin, "ABORT\n")
			return
		}
	}
	mechanism, evidence, err := ObserveEvidence(collectEvidenceLines(s.evidence)).Mechanism(id)
	if err != nil {
		s.authorErr = err
		_, _ = io.WriteString(stdin, "ABORT\n")
		return
	}
	receipt := Receipt{
		Schema:          ReceiptSchema,
		ProtocolSchema:  ProtocolSchema,
		Identity:        id,
		IdentityDigest:  id.Digest(),
		Mechanism:       mechanism,
		Evidence:        evidence,
		InstallRelPath:  s.installRel,
		HasBin:          s.hasBin,
		PublishedAtUnix: c.now().Unix(),
		RequestID:       req.RequestID,
		LauncherSHA256:  s.gitLauncherHash,
	}
	if err := validateInstallRelPath(receipt.InstallRelPath, id.Canonical()); err != nil {
		s.authorErr = err
		_, _ = io.WriteString(stdin, "ABORT\n")
		return
	}
	encoded, err := receipt.Encode()
	if err != nil {
		s.authorErr = err
		_, _ = io.WriteString(stdin, "ABORT\n")
		return
	}
	_, _ = io.WriteString(stdin, base64.StdEncoding.EncodeToString(encoded)+"\n")
}

// interpret maps one transaction's exit status onto the reason taxonomy and
// validates whatever receipt came back.
func (c *Converger) interpret(s *coldSession, id Identity, code int) (Receipt, error) {
	tool := id.Canonical()
	switch code {
	case statusOK:
		if s.receipt == "" {
			return Receipt{}, failf(ReasonProtocolMalformed, "converge", tool, "transaction reported success without a receipt")
		}
		receipt, err := decodeReceiptPayload(s.receipt)
		if err != nil {
			return Receipt{}, err
		}
		// The published receipt is re-validated as if it were a stranger's: a
		// publish path defect must surface here, not at activation time.
		if err := receipt.Validate(id); err != nil {
			return Receipt{}, err
		}
		return receipt, nil
	case statusTimeout:
		return Receipt{}, failf(ReasonTimeout, "converge", tool,
			"transaction exceeded its %d second deadline; the remote process group was terminated and nothing was published",
			c.params().DeadlineSeconds)
	case statusCapacity:
		return Receipt{}, failf(ReasonCapacity, "converge", tool,
			"the worker had less than the required free space before acquisition; no receipt was published")
	case statusLock:
		waited := "the worker mutation lock could not be acquired"
		if len(s.lock) > 0 {
			waited += " after waiting for it"
		}
		return Receipt{}, failf(ReasonLockUnavailable, "converge", tool, "%s", waited)
	case statusProtocol:
		return Receipt{}, failf(ReasonProtocolMalformed, "converge", tool, "the transaction rejected the request payload")
	case statusAborted:
		if s.authorErr != nil {
			return Receipt{}, s.authorErr
		}
		return Receipt{}, failf(ReasonVerificationUnobserved, "converge", tool, "the client refused to author a receipt")
	case statusSignalled:
		return Receipt{}, failf(ReasonTransportLost, "converge", tool,
			"the transaction was signalled before publication; the remote process group was terminated")
	case statusBaseline:
		return Receipt{}, failf(ReasonCompatibilityMismatch, "converge", tool, "the worker baseline is incomplete")
	case statusInstallFail:
		if s.authorErr != nil {
			return Receipt{}, s.authorErr
		}
		return Receipt{}, failf(ReasonInstallFailed, "converge", tool,
			"acquisition or post-install validation failed; state remains inactive")
	case statusStale:
		return Receipt{}, errStaleReceipt
	default:
		return Receipt{}, failf(ReasonProtocolMalformed, "converge", tool, "transaction exited %d", code)
	}
}

func decodeReceiptPayload(payload string) (Receipt, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(payload))
	if err != nil {
		return Receipt{}, failf(ReasonReceiptMalformed, "receipt", "", "receipt payload is not valid base64")
	}
	return DecodeReceipt(raw)
}

// transportFailure classifies a transport error without letting its message —
// which may embed a command line — reach a persisted diagnostic.
func transportFailure(op, tool string, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return failf(ReasonCancelled, op, tool, "cancelled before the worker reported an outcome")
	case errors.Is(err, context.DeadlineExceeded):
		return failf(ReasonTimeout, op, tool, "the transaction deadline elapsed locally")
	default:
		return failf(ReasonTransportLost, op, tool, "the worker channel was lost before an outcome was reported")
	}
}

// Activation is the complete environment for one command: the PATH entries the
// converged identities contribute, plus the worker-owned roots a repository's
// [env] placeholders expand to.
type Activation struct {
	PathEntries  []string
	WorkspaceDir string
	CacheDir     string
}

// Activate builds the activation for a successful result.
//
// It refuses to build a partial environment. An incomplete environment is worse
// than no environment: a command would start, find some tools and fail on
// another in a way that looks like a repository defect rather than a
// convergence failure (FR-009).
func (c *Converger) Activate(req Request, result Result) (Activation, error) {
	if !result.Succeeded() {
		return Activation{}, failf(ReasonInstallFailed, "activate", "",
			"refusing to activate an incomplete environment")
	}
	workspace, err := c.Layout.WorkspacePath(req.Workspace)
	if err != nil {
		return Activation{}, err
	}
	act := Activation{WorkspaceDir: workspace, CacheDir: c.Layout.Cache}
	for _, e := range result.Entries {
		if e.BinPath != "" {
			act.PathEntries = append(act.PathEntries, e.BinPath)
		}
	}
	return act, nil
}

// ExpandEnv resolves the worker-root placeholders a schema-1 [env] table may
// carry.
//
// Expansion belongs here rather than in configuration loading because the
// values are worker-reported: configuration cannot know them, and letting a
// repository supply them directly is exactly the worker-path override IR-004
// forbids.
//
// The placeholder spellings come from internal/config rather than from literals
// here, because [project.requirements] accepts the same two leading
// placeholders and validates them against those constants (issue #7); a rename
// on one side must not leave the other accepting an unexpanded token.
func (a Activation) ExpandEnv(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	replacer := strings.NewReplacer(
		config.PlaceholderRemoteState, a.WorkspaceDir,
		config.PlaceholderRemoteCache, a.CacheDir,
	)
	for name, value := range env {
		out[name] = replacer.Replace(value)
	}
	return out
}
