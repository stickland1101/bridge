package trunk

import "testing"

func TestSpecValidateAndLayer1Rollback(t *testing.T) {
	s := Spec{Name: "trunk", Version: 1, Gates: []string{"green-gate"}, RollbackLayer: 1}
	if err := s.Validate(); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
	if err := (Spec{}).Validate(); err == nil {
		t.Fatal("empty spec must be rejected")
	}
	plan := s.RollbackPlan("train-1")
	if plan.Layer != 1 || plan.TrainID != "train-1" || len(plan.Steps) == 0 {
		t.Fatalf("bad layer1 plan: %+v", plan)
	}
}
