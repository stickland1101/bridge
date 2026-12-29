// Command steer-state is the wiring caller smoke for internal/steerstate:
// steer+ack with invalidates, queue consume, zero-event zero-push.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/steerstate"
)

func main() {
	m := steerstate.NewMachine(30*time.Second, time.Now)
	m.RegisterSession("s1", "ec9091ce", "turn-1")
	m.RegisterOutput("s1", "out-a")
	m.RegisterOutput("s1", "out-b")
	if err := m.Steer("s1", steerstate.SteerMsg{Text: "turn", Invalidates: []string{"out-a"}}); err != nil {
		fatal(err)
	}
	r, err := m.AckSteer("s1", "turn-2", "step-1", []string{"out-a"})
	if err != nil {
		fatal(err)
	}
	m.Queue("s1", "extra")
	if _, ok := m.ConsumeQueue("s1", "turn-3"); ok {
		fatal(fmt.Errorf("queue interrupted current step"))
	}
	m.CompleteStep("s1")
	qr, ok := m.ConsumeQueue("s1", "turn-3")
	if !ok {
		fatal(fmt.Errorf("queue not consumed after step"))
	}
	out := map[string]any{
		"ack_discarded": r.Discarded,
		"deliverable":   m.Deliverable("s1"),
		"queue_turn":    qr.TurnID,
		"pushes":        len(m.Pushes()),
	}
	enc, _ := json.Marshal(out)
	fmt.Println(string(enc))
	if len(m.Pushes()) != 0 || len(m.Deliverable("s1")) != 1 {
		os.Exit(1)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
