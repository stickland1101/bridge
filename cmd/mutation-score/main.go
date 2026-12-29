// Command mutation-score is the CLI caller of mutationscore (tdd-rigor-5):
// it reads killed/total/survived counts and prints score + gate verdict.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/stickland1101/bridge/internal/mutationscore"
)

func main() {
	killed := flag.Int("killed", 0, "killed mutants")
	total := flag.Int("total", 0, "total mutants")
	survived := flag.Int("survived", 0, "survived mutants")
	threshold := flag.Float64("threshold", 0.9, "minimum score")
	enforce := flag.Bool("enforce", false, "block on gate failure")
	flag.Parse()
	score := mutationscore.Score(*killed, *total)
	ok := mutationscore.Gate(score, *threshold, *survived, *enforce)
	fmt.Printf("score=%.4f gate_ok=%v\n", score, ok)
	if !ok {
		os.Exit(1)
	}
}
