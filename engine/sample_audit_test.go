package engine

import (
	"math/rand"
	"testing"
)

func TestSampleNearOptimalZeroTauDeterministic(t *testing.T) {
	// Compile-time guard: AkochanEngine must implement CandidateProvider so EnginePool gets multi-candidate fusion.
	var _ CandidateProvider = (*AkochanEngine)(nil)

	cands := []candScore{
		{OpType: 1, Tile: 5, Score: 1.000},
		{OpType: 1, Tile: 8, Score: 0.999},
	}
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < 20; i++ {
		d := sampleNearOptimal(cands, rng, 0.01, 0, 0)
		if d.Tile != 5 {
			t.Fatalf("tau=0 should deterministically pick max score tile 5, got %+v", d)
		}
		dNeg := sampleNearOptimal(cands, rng, 0.01, -0.5, 0)
		if dNeg.Tile != 5 {
			t.Fatalf("tau<0 should deterministically pick max score tile 5, got %+v", dNeg)
		}
	}
}
