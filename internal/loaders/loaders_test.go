package loaders

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/samuel-adekunle/token-usage/internal/pricing"
)

func TestAntigravityLoader(t *testing.T) {
	tmp := t.TempDir()
	pricingPath, _ := filepath.Abs(filepath.Join("..", "..", "data", "pricing.json"))
	pricingCfg, err := pricing.LoadPricing(context.Background(), pricingPath, "", pricing.RefreshLedgerOptions{CheckUpstream: false})
	if err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(tmp, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT,
			agent_name TEXT,
			nesting_depth INTEGER,
			parent_conversation_id TEXT,
			workspace_uris TEXT
		);
		INSERT INTO conversation_summaries VALUES ('root-11112222', 'Main Feature Work', '', 0, '', '');
		INSERT INTO conversation_summaries VALUES ('child-33334444', '', 'worker', 1, 'root-11112222', '');
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	childLogDir := filepath.Join(tmp, "brain", "child-33334444", ".system_generated", "logs")
	if err := os.MkdirAll(childLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Include a >128KB line to ensure no bufio.Scanner 64KB truncation.
	hugePadding := strings.Repeat("x", 150*1024)
	lines := []string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-19T10:00:00Z","model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":500,"padding":"` + hugePadding + `"}`,
		`{"type":"CHECKPOINT","created_at":"2026-12-19T10:05:00Z","input_tokens":2000,"cache_read_tokens":1000,"output_tokens":200}`,
		`{"type":"USER_MESSAGE","created_at":"2026-12-19T10:06:00Z","text":"hi"}`,
		`{not-json`,
	}
	if err := os.WriteFile(filepath.Join(childLogDir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}

	res := LoadAntigravitySteps(tmp, pricingCfg, true)
	if res.ScannedCount != 1 || res.BadLines != 1 || len(res.Steps) != 2 {
		t.Fatalf("unexpected result: scanned=%d bad=%d steps=%d", res.ScannedCount, res.BadLines, len(res.Steps))
	}

	planner := res.Steps[0]
	if planner.Title != "Subagent: Main Feature Work" || planner.Depth != 1 || !planner.IsSubagent || !planner.IsLabeled || planner.IsCheckpoint {
		t.Fatalf("unexpected planner step: %+v", planner)
	}
	if planner.Total != 10500 || planner.NonCached != 1500 || !planner.IsPriced {
		t.Fatalf("unexpected planner metrics: %+v", planner)
	}
	cp := res.Steps[1]
	if !cp.IsCheckpoint || cp.IsLabeled || cp.IsPriced {
		t.Fatalf("unexpected checkpoint step: %+v", cp)
	}
}

func TestAntigravitySkipsNonPositiveAndClampsNegative(t *testing.T) {
	tmp := t.TempDir()
	pricingPath, _ := filepath.Abs(filepath.Join("..", "..", "data", "pricing.json"))
	pricingCfg, err := pricing.LoadPricing(context.Background(), pricingPath, "", pricing.RefreshLedgerOptions{CheckUpstream: false})
	if err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(tmp, "brain", "conv-zero", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-19T10:00:00Z","model":"gemini-4-neon-high","input_tokens":0,"cache_read_tokens":0,"output_tokens":0}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-19T10:01:00Z","model":"gemini-4-neon-high","input_tokens":-50,"cache_read_tokens":-10,"output_tokens":-5}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-19T10:02:00Z","model":"gemini-4-neon-high","input_tokens":-50,"cache_read_tokens":0,"output_tokens":100}`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	res := LoadAntigravitySteps(tmp, pricingCfg, true)
	if len(res.Steps) != 1 {
		t.Fatalf("got %d steps, want 1", len(res.Steps))
	}
	s := res.Steps[0]
	if s.FreshIn != 0 || s.CacheRead != 0 || s.Output != 100 || s.Total != 100 {
		t.Fatalf("unexpected clamped step: %+v", s)
	}
}

func TestOpencodeLoaderDisjointBucketsAndFallback(t *testing.T) {
	tmp := t.TempDir()
	pricingPath, _ := filepath.Abs(filepath.Join("..", "..", "data", "pricing.json"))
	pricingCfg, err := pricing.LoadPricing(context.Background(), pricingPath, "", pricing.RefreshLedgerOptions{CheckUpstream: false})
	if err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(tmp, "opencode.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE session_v2 (
			id TEXT PRIMARY KEY,
			parent_id TEXT,
			slug TEXT,
			title TEXT,
			model TEXT,
			tokens_input INTEGER,
			tokens_output INTEGER,
			tokens_reasoning INTEGER,
			tokens_cache_read INTEGER,
			tokens_cache_write INTEGER,
			time_created INTEGER,
			time_updated INTEGER
		);
		CREATE TABLE job (
			session_id TEXT,
			child_session_id TEXT
		);
		CREATE TABLE session_message (
			session_id TEXT,
			time_created INTEGER,
			seq INTEGER,
			type TEXT,
			data TEXT
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	tMs := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC).UnixMilli()
	_, err = db.Exec(`INSERT INTO session_v2 VALUES (?, NULL, ?, ?, ?, 0, 0, 0, 0, 0, ?, ?)`,
		"sess_root", "root-slug", "Root OC", `{"providerID":"opencode","id":"hy4-flash-free"}`, tMs, tMs)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO session_v2 VALUES (?, NULL, ?, ?, ?, 0, 0, 0, 0, 0, ?, ?)`,
		"sess_child", "child-slug", "", `{"providerID":"anthropic","id":"claude-opus-5.5"}`, tMs, tMs)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO session_v2 VALUES (?, NULL, ?, ?, ?, 100, 40, 10, 500, 20, ?, ?)`,
		"sess_fallback", "fb-slug", "Fallback Session", "opencode/deepseek-v4.1-flash-free", tMs, tMs)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO job VALUES ('sess_root', 'sess_child')`)
	if err != nil {
		t.Fatal(err)
	}
	msgBytes, _ := json.Marshal(map[string]any{
		"agent": "compaction",
		"model": map[string]any{"providerID": "anthropic", "id": "claude-opus-5.5#thinking"},
		"tokens": map[string]any{
			"input":     1000,
			"output":    200,
			"reasoning": 300,
			"cache":     map[string]any{"read": 4000, "write": 500},
		},
		"time": map[string]any{"completed": tMs},
	})
	_, err = db.Exec(`INSERT INTO session_message VALUES ('sess_child', ?, 1, 'assistant', ?)`, tMs, string(msgBytes))
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	res, err := LoadOpencodeSteps(dbPath, pricingCfg)
	if err != nil {
		t.Fatalf("LoadOpencodeSteps: %v", err)
	}
	if res.ScannedCount != 3 || res.BadLines != 0 || len(res.Steps) != 2 {
		t.Fatalf("unexpected oc result: %+v", res)
	}

	child := res.Steps[0]
	if child.CID != "oc:sess_child" || child.FreshIn != 1500 || child.CacheWrite != 500 || child.CacheRead != 4000 || child.Output != 500 || child.Reasoning != 300 || child.Total != 6000 || child.NonCached != 2000 {
		t.Fatalf("unexpected child step: %+v", child)
	}
	if !child.IsCheckpoint || !child.IsSubagent || child.Depth != 1 || child.Title != "Subagent: Root OC" || child.ModelName != "anthropic/claude-opus-5.5" {
		t.Fatalf("unexpected child metadata: %+v", child)
	}

	fb := res.Steps[1]
	if fb.CID != "oc:sess_fallback" || fb.FreshIn != 120 || fb.CacheRead != 500 || fb.Output != 50 || !fb.IsLabeled {
		t.Fatalf("unexpected fallback step: %+v", fb)
	}

	if got := FormatOpencodeModel(map[string]any{"providerID": "opencode", "id": "hy4-flash-free#high"}); got != "opencode/hy4-flash-free" {
		t.Fatalf("FormatOpencodeModel map = %q", got)
	}
	if got := FormatOpencodeModel(`{"providerID":"x-ai","id":"grok-4.7"}`); got != "x-ai/grok-4.7" {
		t.Fatalf("FormatOpencodeModel json string = %q", got)
	}
	if got := FormatOpencodeModel("vllm/qwen#fast"); got != "vllm/qwen" {
		t.Fatalf("FormatOpencodeModel plain string = %q", got)
	}
}
