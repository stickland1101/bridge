package main

import (
	"strings"
	"testing"
)

func TestVersionBanner(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "0.1.29-test"
	if got := versionBanner(); got != "[acp-remote] version=0.1.29-test" {
		t.Fatalf("versionBanner() = %q", got)
	}
	Version = "  "
	if got := versionBanner(); got != "[acp-remote] version=dev" || !strings.Contains(got, "dev") {
		t.Fatalf("empty Version banner = %q", got)
	}
}
