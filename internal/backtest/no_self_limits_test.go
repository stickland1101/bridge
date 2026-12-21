package backtest

import (
	"testing"
)

func TestNoDefaultActionCacheCaps(t *testing.T) {
	c, err := OpenActionCache(ActionCacheOptions{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxEntries() != 0 || c.MaxBytes() != 0 {
		t.Fatalf("default action cache caps = entries:%d bytes:%d, want unlimited (0/0)", c.MaxEntries(), c.MaxBytes())
	}
}
