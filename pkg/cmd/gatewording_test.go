package cmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ksysoev/muster/pkg/core"
)

// surfaces says which texts about a merge-gate verdict must be specific to it, and whether a person is needed.
type surfaces struct {
	// ci is true when the CI column of the status table shows something other than "-".
	ci bool
	// merge is true when gateMergeText says more than the generic "waiting".
	merge bool
	// log is true when gateText, the log line, says something.
	log bool
	// person is true when core opens an attention item for the verdict.
	person bool
}

// allWaits lists every core.Wait. Add a new value here and to waitSurfaces.
var allWaits = []core.Wait{core.WaitChecks, core.WaitReview, core.WaitMergeable, core.WaitApproval, core.WaitBlocked}

// allKinds lists every core.VerdictKind that is not pending. Add a new value here and to kindSurfaces.
var allKinds = []core.VerdictKind{
	core.VerdictPass, core.VerdictRed, core.VerdictConflict, core.VerdictBehind, core.VerdictChangesRequested,
	core.VerdictDraft, core.VerdictMerged, core.VerdictClosed, core.VerdictUnknown,
}

// waitSurfaces says what a pending verdict that waits for wt must show. It has no default, so that the exhaustive
// linter fails when core gets a Wait that nobody decided about here.
func waitSurfaces(wt core.Wait) surfaces {
	switch wt {
	case core.WaitChecks:
		return surfaces{ci: true, merge: true, log: true}
	case core.WaitReview:
		return surfaces{merge: true, log: true}
	case core.WaitMergeable:
		// GitHub knows in a moment, so the log line stays silent.
		return surfaces{merge: true}
	case core.WaitApproval:
		return surfaces{ci: true, merge: true, log: true, person: true}
	case core.WaitBlocked:
		return surfaces{merge: true, log: true}
	}

	return surfaces{}
}

// kindSurfaces says what a verdict of kind k that is not pending must show. It has no default either.
func kindSurfaces(k core.VerdictKind) surfaces {
	switch k {
	case core.VerdictPending:
		// Covered by waitSurfaces.
		return surfaces{}
	case core.VerdictPass:
		return surfaces{ci: true, merge: true, log: true}
	case core.VerdictRed:
		return surfaces{ci: true, merge: true, log: true}
	case core.VerdictConflict, core.VerdictBehind, core.VerdictChangesRequested:
		return surfaces{merge: true, log: true}
	case core.VerdictDraft, core.VerdictClosed, core.VerdictUnknown:
		// The table says it in the merge column through mergeText, not through gateMergeText.
		return surfaces{log: true}
	case core.GaveUpEnded, core.GaveUpStopped, core.GaveUpFailed:
		// Why muster gave up on a fix, never what the gate says. mergeText shows them as "gave up (...)".
		return surfaces{}
	case core.VerdictMerged:
		// The table and the log line show a merged pull request from the pull request, not from the verdict.
		return surfaces{}
	}

	return surfaces{}
}

// A merge-gate verdict that no surface describes fails with its name, so that a new Wait or VerdictKind cannot go
// without wording in the status table and the log line, or without an attention decision.
func TestGateWording(t *testing.T) {
	cfg := &core.RunConfig{}
	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)

	// What the surfaces say for a verdict that they know nothing about.
	generic := core.Worker{Gate: core.Verdict{Kind: core.VerdictUnknown}}
	genericCI, genericMerge := ciText(&generic), gateMergeText(&generic, cfg)

	check := func(t *testing.T, name string, v core.Verdict, want surfaces, seen map[string]map[string]string) {
		t.Helper()

		w := core.Worker{
			Issue:  1,
			Phase:  core.PhaseFinished,
			Result: &core.WorkerFinished{Status: core.ResultPROpen, PRURL: "https://x/1"},
			Gate:   v,
		}
		got := map[string]string{"ci": ciText(&w), "merge": gateMergeText(&w, cfg), "log": gateText(&w)}

		if want.ci {
			assert.NotEqual(t, genericCI, got["ci"], "%s has no wording in the CI column", name)
		}

		if want.merge {
			assert.NotEqual(t, genericMerge, got["merge"], "%s has no wording in gateMergeText", name)
		}

		if want.log {
			assert.NotEmpty(t, got["log"], "%s has no wording in gateText", name)
		}

		// The CI column says "pending" for checks and for approval alike, so only the other two must differ.
		for surface, shown := range map[string]bool{"merge": want.merge, "log": want.log} {
			if !shown {
				continue
			}

			if other, dup := seen[surface][got[surface]]; dup {
				assert.Failf(t, "same wording", "%s and %s both read %q on %s", name, other, got[surface], surface)
			}

			seen[surface][got[surface]] = name
		}

		s := core.State{Workers: map[int]core.Worker{1: w}}
		opened, _ := core.AttentionChanges(&s, now)
		assert.Equal(t, want.person, len(opened) > 0, "%s: core and the surfaces disagree on whether a person is needed", name)
	}

	t.Run("pending", func(t *testing.T) {
		seen := map[string]map[string]string{"ci": {}, "merge": {}, "log": {}}

		for _, wt := range allWaits {
			check(t, string(wt), core.Verdict{Kind: core.VerdictPending, Wait: wt, Detail: "lint"}, waitSurfaces(wt), seen)
		}
	})

	t.Run("not pending", func(t *testing.T) {
		seen := map[string]map[string]string{"ci": {}, "merge": {}, "log": {}}

		for _, k := range allKinds {
			require.NotEqual(t, core.VerdictPending, k)
			check(t, string(k), core.Verdict{Kind: k, Detail: "main"}, kindSurfaces(k), seen)
		}
	})
}
