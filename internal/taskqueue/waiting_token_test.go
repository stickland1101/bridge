package taskqueue

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWaitingTokenPhaseAndZombieExemption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.json")
	s := Open(path)
	if _, err := s.Enqueue(Ticket{ID: "wait-1", PID: os.Getpid(), StartTicks: SelfStartTicks()}); err != nil {
		t.Fatal(err)
	}
	apps, err := s.Snapshot()
	if err != nil || len(apps) != 1 || apps[0].Phase != PhaseWaitingToken {
		t.Fatalf("默认分段应为 waiting_token: %+v err=%v", apps, err)
	}
	set := s.WaitingTokenSet()
	if !set["wait-1"] {
		t.Fatalf("waiting_token 票据应在豁免集合: %+v", set)
	}
	// 切到 exec 后不再豁免
	if err := s.SetPhase("wait-1", PhaseExec); err != nil {
		t.Fatal(err)
	}
	if s.WaitingTokenSet()["wait-1"] {
		t.Fatal("exec 分段不应被 waiting_token 豁免")
	}
	// 僵尸/死票据（PID 不存在）不豁免
	if _, err := s.Enqueue(Ticket{ID: "wait-dead", PID: 99999999}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPhase("wait-dead", PhaseWaitingToken); err != nil {
		t.Fatal(err)
	}
	if s.WaitingTokenSet()["wait-dead"] {
		t.Fatal("死票据不应进入 waiting_token 豁免集合")
	}
}
