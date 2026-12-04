package ffmpeg

import (
	"testing"

	"newton/internal/domain"
)

func TestParseScdetReadsScoreAndTime(t *testing.T) {
	raw := `lavfi.scd.score=0.512
lavfi.scd.time=1.250
lavfi.scd.score=0.400
lavfi.scd.time=3.000
`
	cuts, err := parseScdet(raw)
	if err != nil {
		t.Fatalf("parseScdet(): %v", err)
	}
	if len(cuts) != 2 {
		t.Fatalf("cuts = %d, want 2: %+v", len(cuts), cuts)
	}
	if cuts[0].Time != 1250 || cuts[0].Score != 0.512 {
		t.Fatalf("first cut = %+v, want time 1250 score 0.512", cuts[0])
	}
	if cuts[1].Time != 3000 || cuts[1].Score != 0.4 {
		t.Fatalf("second cut = %+v, want time 3000 score 0.4", cuts[1])
	}
}

func TestParseScdetSkipsUnusableLines(t *testing.T) {
	raw := `lavfi.scd.score=0.900
lavfi.scd.time=not-a-number
lavfi.scd.score=0.800
lavfi.scd.time=-1
lavfi.scd.score=0.700
lavfi.scd.time=2.500
unknown.field=1
`
	cuts, err := parseScdet(raw)
	if err != nil {
		t.Fatalf("parseScdet(): %v", err)
	}
	if len(cuts) != 1 {
		t.Fatalf("cuts = %d, want 1: %+v", len(cuts), cuts)
	}
	if cuts[0].Time != 2500 || cuts[0].Score != 0.7 {
		t.Fatalf("cut = %+v, want time 2500 score 0.7", cuts[0])
	}
}

func TestNormalizeCutsCollapsesNearbyCandidates(t *testing.T) {
	cuts := normalizeCuts([]domain.Cut{
		{Time: 1000, Score: 0.2},
		{Time: 1050, Score: 0.6},
		{Time: 1100, Score: 0.3},
		{Time: 3000, Score: 0.4},
	})
	if len(cuts) != 2 {
		t.Fatalf("cuts = %d, want 2: %+v", len(cuts), cuts)
	}
	if cuts[0].Time != 1050 || cuts[0].Score != 0.6 {
		t.Fatalf("first cut = %+v, want the strongest candidate at 1050", cuts[0])
	}
	if cuts[1].Time != 3000 {
		t.Fatalf("second cut = %+v, want 3000", cuts[1])
	}
}

func TestNormalizeCutsDropsNonPositiveTimes(t *testing.T) {
	cuts := normalizeCuts([]domain.Cut{{Time: 0, Score: 0.9}, {Time: -5, Score: 0.9}})
	if len(cuts) != 0 {
		t.Fatalf("cuts = %+v, want none at or below zero", cuts)
	}
}
