package bridgedb

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// 变异补强 (green-gate mutation 78.38): 每字段校验独立触发、边界值、
// degraded、多 subject 排序/替换隔离、未知 metric 与 observed_at 取最大。
func TestBackpressureValidationEachField(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bp.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := BackpressureSample{ObservedAtMS: 1000, Subject: "q", Queued: 1, Running: 1, OldestAgeMS: 1, Snoozed: 1}
	bad := map[string]func(*BackpressureSample){
		"observed zero":     func(v *BackpressureSample) { v.ObservedAtMS = 0 },
		"observed negative": func(v *BackpressureSample) { v.ObservedAtMS = -1 },
		"subject empty":     func(v *BackpressureSample) { v.Subject = "" },
		"subject leading -": func(v *BackpressureSample) { v.Subject = "-q" },
		"subject space":     func(v *BackpressureSample) { v.Subject = "a b" },
		"subject slash":     func(v *BackpressureSample) { v.Subject = "a/b" },
		"subject too long":  func(v *BackpressureSample) { v.Subject = strings.Repeat("a", 129) },
		"queued negative":   func(v *BackpressureSample) { v.Queued = -1 },
		"running negative":  func(v *BackpressureSample) { v.Running = -1 },
		"oldest negative":   func(v *BackpressureSample) { v.OldestAgeMS = -1 },
		"snoozed negative":  func(v *BackpressureSample) { v.Snoozed = -1 },
	}
	for name, mut := range bad {
		v := base
		mut(&v)
		if err := s.RecordBackpressure(ctx, v); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v; want ErrInvalid", name, err)
		}
	}
	// 拒绝不得落行。
	if got, err := s.LatestBackpressure(ctx); err != nil || len(got) != 0 {
		t.Fatalf("after rejects latest = %+v, %v; want empty", got, err)
	}
	// 边界: observed=1、全零计数、128 字符 subject 均合法且原样读回。
	edge := BackpressureSample{ObservedAtMS: 1, Subject: strings.Repeat("a", 128)}
	if err := s.RecordBackpressure(ctx, edge); err != nil {
		t.Fatalf("boundary sample rejected: %v", err)
	}
	got, err := s.LatestBackpressure(ctx)
	if err != nil || len(got) != 1 || got[0] != edge {
		t.Fatalf("boundary latest = %+v, %v; want %+v", got, err, edge)
	}
}

func TestBackpressureDegradedStore(t *testing.T) {
	s := &Store{degraded: "schema too new"}
	if err := s.RecordBackpressure(context.Background(),
		BackpressureSample{ObservedAtMS: 1, Subject: "q"}); !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("degraded record err = %v; want ErrSchemaTooNew", err)
	}
	if got, err := s.LatestBackpressure(context.Background()); got != nil || !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("degraded latest = %+v, %v; want nil, ErrSchemaTooNew", got, err)
	}
}

func TestBackpressureMultiSubjectSortAndIsolation(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bp.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// 逆序写入,读回须按 subject 升序;各字段取不同值防 get/set 串位。
	for _, in := range []BackpressureSample{
		{ObservedAtMS: 3000, Subject: "zeta", Queued: 30, Running: 31, OldestAgeMS: 32, Snoozed: 33},
		{ObservedAtMS: 1000, Subject: "alpha", Queued: 10, Running: 11, OldestAgeMS: 12, Snoozed: 13},
		{ObservedAtMS: 2000, Subject: "mid", Queued: 20, Running: 21, OldestAgeMS: 22, Snoozed: 23},
	} {
		if err := s.RecordBackpressure(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	// nil ctx 不崩。
	got, err := s.LatestBackpressure(nil) //nolint:staticcheck // 故意测 nil ctx 兜底
	if err != nil || len(got) != 3 {
		t.Fatalf("latest = %+v, %v", got, err)
	}
	if got[0].Subject != "alpha" || got[1].Subject != "mid" || got[2].Subject != "zeta" {
		t.Fatalf("order = %s,%s,%s; want alpha,mid,zeta", got[0].Subject, got[1].Subject, got[2].Subject)
	}
	if got[0].Queued != 10 || got[0].Running != 11 || got[0].OldestAgeMS != 12 || got[0].Snoozed != 13 || got[0].ObservedAtMS != 1000 {
		t.Fatalf("alpha = %+v", got[0])
	}
	// 替换 mid 不得影响 alpha/zeta。
	if err := s.RecordBackpressure(ctx, BackpressureSample{ObservedAtMS: 4000, Subject: "mid", Queued: 99}); err != nil {
		t.Fatal(err)
	}
	got, err = s.LatestBackpressure(ctx)
	if err != nil || len(got) != 3 || got[1].Queued != 99 || got[1].Running != 0 ||
		got[0].Queued != 10 || got[2].Queued != 30 {
		t.Fatalf("after replace = %+v, %v", got, err)
	}
}

func TestBackpressureLatestIgnoresForeignAndUnknownRows(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bp.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	in := BackpressureSample{ObservedAtMS: 5000, Subject: "q", Queued: 4, Running: 5, OldestAgeMS: 6, Snoozed: 7}
	if err := s.RecordBackpressure(ctx, in); err != nil {
		t.Fatal(err)
	}
	// 同 subject 异 source 行、未知 metric 行、更旧 observed_at 行:
	// 都不得污染样本;observed_at 取最大而非最后扫描行。
	for _, row := range []struct {
		at     int64
		source string
		metric string
		value  float64
	}{
		{9000, "other", "bp.queued", 111},
		{8000, BackpressureMetricSource, "bp.unknown", 222},
		{1000, BackpressureMetricSource, "bp.running", 5},
	} {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO metrics_samples (observed_at,source,subject,metric,value,unit,labels_json)
			 VALUES(?,?,'q',?,?,'count','{}')`,
			row.at, row.source, row.metric, row.value); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.LatestBackpressure(ctx)
	if err != nil || len(got) != 1 {
		t.Fatalf("latest = %+v, %v", got, err)
	}
	// 未知 metric 行 observed_at=8000 是同 source 最大,样本时间随之;
	// 但各计数字段不被异 source/未知 metric 改写。
	if got[0].Queued != 4 || got[0].Running != 5 || got[0].OldestAgeMS != 6 || got[0].Snoozed != 7 {
		t.Fatalf("polluted sample = %+v", got[0])
	}
	if got[0].ObservedAtMS != 8000 {
		t.Fatalf("observed_at = %d; want max 8000", got[0].ObservedAtMS)
	}
	// Record 替换只清本 source 本 subject:异 source 行保留。
	if err := s.RecordBackpressure(ctx, BackpressureSample{ObservedAtMS: 6000, Subject: "q", Queued: 1}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM metrics_samples WHERE source='other' AND subject='q'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("foreign rows = %d, %v; want 1 preserved", n, err)
	}
	got, err = s.LatestBackpressure(ctx)
	if err != nil || len(got) != 1 || got[0].Queued != 1 || got[0].ObservedAtMS != 6000 {
		t.Fatalf("after re-record = %+v, %v", got, err)
	}
}
