package main

import "testing"

func TestNormalizeStepSyncRequestUsesDistance(t *testing.T) {
	req, _, _, err := normalizeStepSyncRequest(StepSyncRequest{
		SourceType: "sensor",
		SyncType:   "realtime",
		StepCount:  1000,
		DistanceM:  800,
	})
	if err != nil {
		t.Fatalf("normalizeStepSyncRequest returned error: %v", err)
	}

	if req.DistanceM != 800 {
		t.Fatalf("DistanceM = %d, want 800", req.DistanceM)
	}
}

func TestNormalizeStepSyncRequestCalculatesDistanceFromSteps(t *testing.T) {
	req, _, _, err := normalizeStepSyncRequest(StepSyncRequest{
		StepCount: 2000,
		StrideM:   0.75,
	})
	if err != nil {
		t.Fatalf("normalizeStepSyncRequest returned error: %v", err)
	}

	if req.DistanceM != 1500 {
		t.Fatalf("DistanceM = %d, want 1500", req.DistanceM)
	}
}

func TestGetAttackDistanceMMatchesBalanceFormula(t *testing.T) {
	distance := getAttackDistanceM(5)
	if round2(distance) != 97.62 {
		t.Fatalf("getAttackDistanceM(5) = %.2f, want 97.62", distance)
	}
}
