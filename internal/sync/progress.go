// Progress parsing requires rsync's progress2 format. Capability probing keeps
// older clients usable; parsing removes only complete numeric progress records
// so convergence and Git-object repair retain non-progress record content.
// Non-progress CR framing becomes LF to preserve line boundaries; rsync escapes
// filename control characters, so this never rewrites a literal filename CR.
package sync

import (
	"context"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/L3DigitalNet/rexec/internal/exec"
)

// ProgressEvent describes one rsync pass. Bytes are pass-local processed bytes,
// not wire bytes or a completion percentage. HasBytes distinguishes an observed
// zero from an unknown counter. PhaseOnly identifies unsupported clients.
type ProgressEvent struct {
	Phase     string
	Bytes     uint64
	HasBytes  bool
	PhaseOnly bool
}

func (s *Syncer) runProgress(ctx context.Context, c exec.Cmd, phase string) (string, int, error) {
	if s.Progress == nil {
		return s.run(ctx, c)
	}
	s.progressOnce.Do(func() {
		_, code, err := s.run(ctx, exec.Cmd{Argv: []string{s.rsyncPath(), "--info=progress2,name0", "--outbuf=N", "--version"}, Stderr: io.Discard})
		s.progressCapable = code == 0 && err == nil
	})
	s.Progress(ProgressEvent{Phase: phase, PhaseOnly: !s.progressCapable})
	if !s.progressCapable {
		return s.run(ctx, c)
	}
	argv := make([]string, 0, len(c.Argv)+2)
	argv = append(argv, c.Argv[0], "--info=progress2,name0", "--outbuf=N")
	c.Argv = append(argv, c.Argv[1:]...)
	parser := &progressParser{observe: func(bytes uint64) { s.Progress(ProgressEvent{Phase: phase, Bytes: bytes, HasBytes: true}) }}
	var code int
	var err error
	if s.Run != nil {
		// Existing scripted runners return captured stdout. Production alone owns
		// streaming; accepting both forms keeps the injection contract unchanged.
		var out string
		out, code, err = s.Run(ctx, c)
		if _, writeErr := parser.Write([]byte(out)); writeErr != nil {
			return "", code, writeErr
		}
	} else {
		c.Stdout = parser
		code, err = exec.Run(ctx, c)
	}
	parser.finish()
	return parser.evidence.String(), code, err
}

// A progress record is short and numeric. Oversized records are passed through
// immediately rather than letting a filename or diagnostic grow parser memory.
const progressRecordLimit = 512

// Rsync 3.5.2 appends B to the byte count and uses KB/s where older versions use kB/s.
var progressRecord = regexp.MustCompile(`^\s*([0-9][0-9,]*)B?\s+[0-9]+%\s+[0-9.]+[kKMGTPE]?B/s\s+(?:[0-9]+:[0-9]{2}:[0-9]{2}|\?\?:\?\?:\?\?)(\s+\(xfr#[0-9]+, (to|ir)-chk=[0-9]+/[0-9]+\))?\s*$`)

type progressParser struct {
	pending     []byte
	passthrough bool
	evidence    strings.Builder
	observe     func(uint64)
}

func (p *progressParser) Write(data []byte) (int, error) {
	for _, b := range data {
		if p.passthrough {
			if b == '\r' {
				p.evidence.WriteByte('\n')
			} else {
				p.evidence.WriteByte(b)
			}
			if b == '\r' || b == '\n' {
				p.passthrough = false
			}
			continue
		}
		if b == '\r' || b == '\n' {
			p.record([]byte{b})
			continue
		}
		p.pending = append(p.pending, b)
		if len(p.pending) > progressRecordLimit {
			p.evidence.Write(p.pending)
			p.pending = p.pending[:0]
			p.passthrough = true
		}
	}
	return len(data), nil
}

func (p *progressParser) record(delimiter []byte) {
	// Rsync starts each refresh with a CR, including a clearing CR immediately
	// before the next itemize line. Keeping that empty refresh would prefix the
	// itemize field and hide it from the convergence parser.
	if len(p.pending) == 0 && len(delimiter) == 1 && delimiter[0] == '\r' {
		return
	}
	match := progressRecord.FindSubmatch(p.pending)
	if match != nil {
		bytes, err := strconv.ParseUint(strings.ReplaceAll(string(match[1]), ",", ""), 10, 64)
		if err == nil {
			p.observe(bytes)
			p.pending = p.pending[:0]
			return
		}
	}
	p.evidence.Write(p.pending)
	if len(delimiter) == 1 && delimiter[0] == '\r' {
		p.evidence.WriteByte('\n')
	} else {
		p.evidence.Write(delimiter)
	}
	p.pending = p.pending[:0]
}

func (p *progressParser) finish() { p.record(nil) }
