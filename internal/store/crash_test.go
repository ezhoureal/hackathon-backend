package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const crashEnv = "STORE_CRASH_HELPER_DB"

// TestCrashHelper is the child process of TestKill9KeepsPairsAtomic: it writes alert + state pairs
// until it is killed.
func TestCrashHelper(t *testing.T) {
	path := os.Getenv(crashEnv)
	if path == "" {
		t.Skip("helper process only")
	}
	s, err := Open(context.Background(), path, WriterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	run := os.Getenv(crashEnv + "_RUN")
	for i := 0; ; i++ {
		sym := fmt.Sprintf("%s-%d", run, i)
		op := WriteOp{
			Transitions: []StateTransition{{RuleID: "r", Symbol: sym, WasTrue: true, At: t0}},
			Alerts:      []Alert{{RuleID: "r", UserID: "u", Symbol: sym, TriggeredAt: t0}},
			Candles:     []CandleRow{{Symbol: "C", Interval: "1min", Start: t0.Add(time.Duration(i) * time.Second)}},
		}
		if err := s.Writer.Submit(context.Background(), op); err != nil {
			t.Fatal(err)
		}
	}
}

func TestKill9KeepsPairsAtomic(t *testing.T) {
	if testing.Short() || os.Getenv(crashEnv) != "" {
		t.Skip("slow")
	}
	path := filepath.Join(t.TempDir(), "crash.db")
	for run := range 5 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$")
		cmd.Env = append(os.Environ(), crashEnv+"="+path, fmt.Sprintf("%s_RUN=%d", crashEnv, run))
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(300+rand.IntN(300)) * time.Millisecond)
		if err := cmd.Process.Kill(); err != nil { // SIGKILL
			t.Fatal(err)
		}
		_ = cmd.Wait()

		s, err := Open(context.Background(), path, WriterOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var ok string
		if err := s.Read.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
			t.Fatalf("integrity_check = %q, %v", ok, err)
		}
		alerts := count(t, s, `SELECT count(*) FROM alerts`)
		states := count(t, s, `SELECT count(*) FROM rule_state WHERE was_true = 1 AND fire_seq = 1`)
		orphans := count(t, s, `SELECT count(*) FROM alerts a LEFT JOIN rule_state r
			ON r.rule_id = a.rule_id AND r.symbol = a.symbol WHERE r.was_true IS NOT 1`)
		if alerts != states || orphans != 0 {
			t.Fatalf("run %d: %d alerts, %d true states, %d alerts without state", run, alerts, states, orphans)
		}
		if alerts == 0 {
			t.Fatalf("run %d: helper committed nothing", run)
		}
		t.Logf("run %d: %d pairs survived", run, alerts)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
