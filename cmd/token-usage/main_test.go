package main

import (
	"path/filepath"
	"testing"
)

func TestParseArgs(t *testing.T) {
	dp := defaultPaths()

	f, err := parseArgs([]string{
		"--db", "/tmp/a.db",
		"--output=/tmp/out.json",
		"--no-opencode",
		"--no-price-check",
		"--source", "opencode",
		"--port", "9090",
		"--json",
		"--dry-run",
		"--force",
		"--no-refresh",
	}, dp)
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if f.dbPath != "/tmp/a.db" || f.snapshotPath != "/tmp/out.json" || f.opencodeDBPath != "" {
		t.Fatalf("unexpected paths: %+v", f)
	}
	if f.checkUpstream || f.source != "opencode" || f.port != 9090 || !f.jsonOut || !f.dryRun || !f.force || !f.noRefresh {
		t.Fatalf("unexpected flags: %+v", f)
	}

	// Deprecated alias --duckdb must still work.
	aliasFlags, err := parseArgs([]string{"--duckdb", "~/test.duckdb"}, dp)
	if err != nil {
		t.Fatalf("parseArgs --duckdb: %v", err)
	}
	wantDuck := filepath.Join(dp.home, "test.duckdb")
	if aliasFlags.dbPath != wantDuck {
		t.Fatalf("alias dbPath = %q, want %q", aliasFlags.dbPath, wantDuck)
	}

	if _, err := parseArgs([]string{"--source", "invalid"}, dp); err == nil {
		t.Fatal("expected error for invalid --source")
	}
	if _, err := parseArgs([]string{"--port", "70000"}, dp); err == nil {
		t.Fatal("expected error for invalid --port")
	}
	if _, err := parseArgs([]string{"--unknown"}, dp); err == nil {
		t.Fatal("expected error for unknown flag")
	}
}
