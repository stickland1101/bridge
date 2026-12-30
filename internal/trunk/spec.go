package trunk

import (
	"errors"
	"fmt"
)

// ErrInvalidInput is returned when a declarative spec is incomplete.
var ErrInvalidInput = errors.New("invalid input")

// Spec is the declarative trunk specification (gate #7): name, version,
// required gates and rollback layer are declared, not hard-coded.
type Spec struct {
	Name          string   `json:"name"`
	Version       int      `json:"version"`
	Gates         []string `json:"gates"`
	RollbackLayer int      `json:"rollback_layer"`
}

// Validate rejects empty/incomplete specs (declarative gate #7).
// Validate rejects empty/incomplete specs.
func (s Spec) Validate() error {
	if s.Name == "" || s.Version <= 0 || len(s.Gates) == 0 || s.RollbackLayer < 1 {
		return fmt.Errorf("%w: spec incomplete", ErrInvalidInput)
	}
	return nil
}

// RollbackPlan is the layer-1 rollback: revert the landed train.
type RollbackPlan struct {
	Layer   int
	TrainID string
	Steps   []string
}

// RollbackPlan returns the declarative rollback steps for a train.
func (s Spec) RollbackPlan(trainID string) RollbackPlan {
	return RollbackPlan{Layer: s.RollbackLayer, TrainID: trainID,
		Steps: layer1Steps(trainID)}
}

func layer1Steps(trainID string) []string {
	return []string{"freeze-land", "revert-train:" + trainID, "re-gate", "unfreeze"}
}
