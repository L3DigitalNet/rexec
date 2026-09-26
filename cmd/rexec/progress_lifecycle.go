package main

// enterPhase keeps live diagnostics independent of optional persistent history.
// The public progress vocabulary distinguishes tool convergence from mirror
// verification without changing the history schema or failure classifications.
func (rc *runContext) enterPhase(rec *runRecorder, phase string) {
	rec.enterPhase(phase)
	switch phase {
	case phaseCompatibility:
		rc.progress.phase("compatibility")
	case phaseConvergence:
		rc.progress.phase("tool-convergence")
	case phaseLock:
		rc.progress.phase("workspace-lock")
	case phaseLayout:
		rc.progress.phase("worker-exclusion")
	case phaseSync:
		rc.progress.phase("mirror-preparation")
	case phaseGitContext:
		rc.progress.phase("git-context-preparation")
	case phaseExecute:
		rc.progress.pause()
	case phasePull:
		rc.progress.phase("artifact-pull")
	}
}
