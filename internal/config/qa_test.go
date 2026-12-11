package config

import (
	"testing"

	"newton/internal/domain"
)

func TestQAThresholdsApplyProfileAndOverrides(t *testing.T) {
	thresholds, err := (QAConfig{Profile: domain.QAStrict}).Thresholds()
	if err != nil {
		t.Fatalf("strict thresholds: %v", err)
	}
	if thresholds.FailOn != domain.QAWarning || thresholds.MaxAudioDriftMS != 40 {
		t.Fatalf("strict thresholds = %+v", thresholds)
	}
	blank := 0.01
	drift := int64(250)
	custom, err := (QAConfig{
		Profile: domain.QAStrict, BlankVarianceMax: &blank, MaxAudioDriftMS: &drift,
	}).Thresholds()
	if err != nil {
		t.Fatalf("custom thresholds: %v", err)
	}
	if custom.BlankVarianceMax != blank || custom.MaxAudioDriftMS != drift || custom.MaxDurationDriftMS != 50 {
		t.Fatalf("overridden thresholds = %+v", custom)
	}
	if _, err := (QAConfig{Profile: "cinematic"}).Thresholds(); domain.CodeOf(err) != domain.CodeConfig {
		t.Fatalf("unknown profile error = %v", err)
	}
}
