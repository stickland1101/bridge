// Package mutationscore scores mutation runs and gates enforce rollout.
package mutationscore

// Score is killed/total; an empty mutant set scores 1 (nothing survived).
func Score(killed, total int) float64 {
	if total == 0 {
		return 1
	}
	return float64(killed) / float64(total)
}

// Gate blocks only in enforce mode when score is below threshold or mutants survived.
func Gate(score, threshold float64, survived int, enforce bool) bool {
	bad := score < threshold || survived > 0
	return !(bad && enforce)
}

// Window is enforce-ready after >=20 shadow samples with no false block.
func Window(samples int, falseBlock bool) bool {
	return samples >= 20 && !falseBlock
}
