package trunk

import (
	"errors"
	"reflect"
	"testing"
)

func TestSpecValidateAndLayer1Rollback(t *testing.T) {
	valid := Spec{Name: "trunk", Version: 1, Gates: []string{"green-gate"}, RollbackLayer: 1}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
	invalid := []Spec{
		{Name: "", Version: 1, Gates: []string{"g"}, RollbackLayer: 1},
		{Name: "trunk", Version: 0, Gates: []string{"g"}, RollbackLayer: 1},
		{Name: "trunk", Version: -1, Gates: []string{"g"}, RollbackLayer: 1},
		{Name: "trunk", Version: 1, Gates: nil, RollbackLayer: 1},
		{Name: "trunk", Version: 1, Gates: []string{}, RollbackLayer: 1},
		{Name: "trunk", Version: 1, Gates: []string{"g"}, RollbackLayer: 0},
		{},
	}
	for i, s := range invalid {
		if err := s.Validate(); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("case %d: want ErrInvalidInput, got %v", i, err)
		}
	}
	plan := valid.RollbackPlan("train-1")
	want := []string{"freeze-land", "revert-train:train-1", "re-gate", "unfreeze"}
	if plan.Layer != 1 || plan.TrainID != "train-1" || !reflect.DeepEqual(plan.Steps, want) {
		t.Fatalf("bad layer1 plan: %+v", plan)
	}
}
