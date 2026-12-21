package loaders

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/samuel-adekunle/token-usage/internal/pricing"
	"github.com/samuel-adekunle/token-usage/internal/types"
)

type AgyMetaEntry struct {
	Title         string
	AgentName     string
	NestingDepth  int
	ParentID      string
	WorkspaceURIs string
}

func readonlySQLiteDSN(dbPath string) (string, error) {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return "", err
	}
	u := url.URL{
		Scheme:   "file",
		Path:     absPath,
		RawQuery: "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)",
	}
	return u.String(), nil
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

func prefixBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func LoadConversationMetadata(dbPath string) (map[string]AgyMetaEntry, error) {
	meta := map[string]AgyMetaEntry{}
	if !fileExists(dbPath) {
		return meta, nil
	}
	dsn, err := readonlySQLiteDSN(dbPath)
	if err != nil {
		return meta, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return meta, err
	}
	defer db.Close()

	rows, err := db.Query(`
		SELECT conversation_id, title, agent_name, nesting_depth,
		       parent_conversation_id, workspace_uris
		FROM conversation_summaries
	`)
	if err != nil {
		return meta, err
	}
	defer rows.Close()

	for rows.Next() {
		var cid string
		var title, agentName, parentID, workspaceURIs sql.NullString
		var nestingDepth sql.NullInt64
		if err := rows.Scan(&cid, &title, &agentName, &nestingDepth, &parentID, &workspaceURIs); err != nil {
			return meta, err
		}
		meta[cid] = AgyMetaEntry{
			Title:         strings.TrimSpace(title.String),
			AgentName:     strings.TrimSpace(agentName.String),
			NestingDepth:  int(nestingDepth.Int64),
			ParentID:      strings.TrimSpace(parentID.String),
			WorkspaceURIs: workspaceURIs.String,
		}
	}
	return meta, rows.Err()
}

func ResolveConversationDisplay(cid string, meta map[string]AgyMetaEntry) (string, int) {
	info, ok := meta[cid]
	if !ok {
		return fmt.Sprintf("Conversation (%s)", prefixBytes(cid, 8)), 0
	}
	depth := info.NestingDepth
	if info.Title != "" {
		return info.Title, depth
	}
	isSubagent := depth > 0 || info.ParentID != ""
	if isSubagent {
		seen := map[string]bool{cid: true}
		cursorID := info.ParentID
		parentTitle := ""
		for cursorID != "" && !seen[cursorID] {
			seen[cursorID] = true
			parent, exists := meta[cursorID]
			if !exists {
				break
			}
			if parent.Title != "" {
				parentTitle = parent.Title
				break
			}
			cursorID = parent.ParentID
		}
		minDepth := depth
		if minDepth < 1 {
			minDepth = 1
		}
		if parentTitle != "" {
			return "Subagent: " + parentTitle, minDepth
		}
		if info.AgentName != "" {
			return info.AgentName, minDepth
		}
		return fmt.Sprintf("Subagent (%s)", prefixBytes(cid, 8)), minDepth
	}
	return fmt.Sprintf("Untitled (%s)", prefixBytes(cid, 8)), depth
}

type stepParams struct {
	source       string
	cid          string
	displayID    string
	dt           time.Time
	freshIn      int64
	cacheWrite   int64
	cacheRead    int64
	output       int64
	reasoning    int64
	isSubagent   bool
	depth        int
	title        string
	isCheckpoint bool
	isLabeled    bool
	modelName    string
	pricingCfg   types.PricingConfig
}

func buildStep(p stepParams) types.StepRecord {
	dayKey := types.FormatUTCDay(p.dt)
	total := p.freshIn + p.cacheRead + p.output
	nonCached := p.freshIn + p.output
	stepCost := pricing.CalcStepCost(
		p.pricingCfg,
		p.modelName,
		dayKey,
		p.freshIn,
		p.cacheRead,
		p.output,
		p.cacheWrite,
	)
	isoWeek := types.GetISOWeekParts(p.dt).Key
	isPriced := stepCost != nil
	var costIn, costCr, costOut, costSaved float64
	var pricedTokens int64
	if isPriced {
		costIn = stepCost.CostIn
		costCr = stepCost.CostCr
		costOut = stepCost.CostOut
		costSaved = stepCost.CostSaved
		pricedTokens = total
	}
	return types.StepRecord{
		Source:       p.source,
		CID:          p.cid,
		DisplayID:    p.displayID,
		TsMs:         p.dt.UTC().UnixMilli(),
		TsISO:        types.FormatUTCISOSeconds(p.dt),
		DayKey:       dayKey,
		ISOWeek:      isoWeek,
		Weekday:      types.GetPythonWeekday(p.dt),
		Hour:         p.dt.UTC().Hour(),
		FreshIn:      p.freshIn,
		CacheWrite:   p.cacheWrite,
		CacheRead:    p.cacheRead,
		Output:       p.output,
		Reasoning:    p.reasoning,
		Total:        total,
		NonCached:    nonCached,
		IsSubagent:   p.isSubagent,
		Depth:        p.depth,
		Title:        p.title,
		IsCheckpoint: p.isCheckpoint,
		IsLabeled:    p.isLabeled,
		ModelName:    p.modelName,
		CostIn:       costIn,
		CostCr:       costCr,
		CostOut:      costOut,
		CostSaved:    costSaved,
		PricedTokens: pricedTokens,
		IsPriced:     isPriced,
	}
}

func listTranscriptFiles(antigravityDir string) []string {
	brainDir := filepath.Join(antigravityDir, "brain")
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		return nil
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(brainDir, entry.Name(), ".system_generated", "logs", "transcript.jsonl")
		if fileExists(candidate) {
			files = append(files, candidate)
		}
	}
	sort.Strings(files)
	return files
}

func rawToNonNegInt64(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	if strings.HasPrefix(s, "\"") {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0
		}
		s = strings.TrimSpace(str)
		if s == "" {
			return 0
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	n := int64(math.Trunc(f))
	if n > 0 {
		return n
	}
	return 0
}

func rawToString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func anyToNonNegInt64(val any) int64 {
	var f float64
	switch v := val.(type) {
	case nil:
		return 0
	case int64:
		if v > 0 {
			return v
		}
		return 0
	case int:
		if v > 0 {
			return int64(v)
		}
		return 0
	case float64:
		f = v
	case float32:
		f = float64(v)
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return 0
		}
		f = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0
		}
		f = parsed
	case bool:
		if v {
			return 1
		}
		return 0
	default:
		return 0
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	n := int64(math.Trunc(f))
	if n > 0 {
		return n
	}
	return 0
}

func msToUTC(val any) (time.Time, bool) {
	var f float64
	switch v := val.(type) {
	case nil:
		return time.Time{}, false
	case int64:
		f = float64(v)
	case int:
		f = float64(v)
	case float64:
		f = v
	case float32:
		f = float64(v)
	case json.Number:
		parsed, err := v.Float64()
		if err != nil {
			return time.Time{}, false
		}
		f = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return time.Time{}, false
		}
		f = parsed
	default:
		return time.Time{}, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(math.Trunc(f))).UTC(), true
}

func isJSTruthy(val any) bool {
	switch v := val.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0 && !math.IsNaN(v)
	case int:
		return v != 0
	case int64:
		return v != 0
	case json.Number:
		f, err := v.Float64()
		return err == nil && f != 0 && !math.IsNaN(f)
	default:
		return true
	}
}

func LoadAntigravitySteps(antigravityDir string, pricingCfg types.PricingConfig, quiet bool) types.LoadStepsResult {
	metaMap, err := LoadConversationMetadata(filepath.Join(antigravityDir, "conversation_summaries.db"))
	if err != nil && !quiet {
		fmt.Fprintf(os.Stderr, "Warning: failed reading conversation_summaries.db: %v\n", err)
	}
	transcriptFiles := listTranscriptFiles(antigravityDir)
	if !quiet && len(transcriptFiles) <= 2 {
		fmt.Fprintf(
			os.Stderr,
			"Warning: only %d transcript file(s) found under %s/brain/. Check path or filesystem permissions if running inside a restricted sandbox.\n",
			len(transcriptFiles),
			antigravityDir,
		)
	}

	steps := []types.StepRecord{}
	badLines := 0

	for _, tfPath := range transcriptFiles {
		cid := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(tfPath))))
		title, depth := ResolveConversationDisplay(cid, metaMap)
		metaEntry := metaMap[cid]
		isSubagent := depth > 0 || metaEntry.ParentID != ""

		f, err := os.Open(tfPath)
		if err != nil {
			if !quiet {
				fmt.Fprintf(os.Stderr, "Warning: failed reading %s: %v\n", tfPath, err)
			}
			continue
		}

		reader := bufio.NewReaderSize(f, 64*1024)
		for {
			rawLine, readErr := reader.ReadBytes('\n')
			if len(rawLine) > 0 {
				line := strings.TrimSpace(string(rawLine))
				if line != "" {
					var obj map[string]json.RawMessage
					if err := json.Unmarshal([]byte(line), &obj); err != nil || obj == nil {
						badLines++
					} else {
						hasTokenKey := false
						for k := range obj {
							if strings.Contains(strings.ToLower(k), "token") {
								hasTokenKey = true
								break
							}
						}
						if hasTokenKey {
							if dt, ok := pricing.ParseISOUTC(rawToString(obj["created_at"])); ok {
								freshIn := rawToNonNegInt64(obj["input_tokens"])
								cacheRead := rawToNonNegInt64(obj["cache_read_tokens"])
								output := rawToNonNegInt64(obj["output_tokens"])
								if freshIn+cacheRead+output > 0 {
									stepType := rawToString(obj["type"])
									modelName := strings.TrimSpace(rawToString(obj["model"]))
									steps = append(steps, buildStep(stepParams{
										source:       types.SourceAntigravity,
										cid:          cid,
										displayID:    prefixBytes(cid, 8),
										dt:           dt,
										freshIn:      freshIn,
										cacheWrite:   0,
										cacheRead:    cacheRead,
										output:       output,
										reasoning:    0,
										isSubagent:   isSubagent,
										depth:        depth,
										title:        title,
										isCheckpoint: stepType == "CHECKPOINT",
										isLabeled:    stepType == "PLANNER_RESPONSE" && modelName != "",
										modelName:    modelName,
										pricingCfg:   pricingCfg,
									}))
								}
							}
						}
					}
				}
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				if !quiet {
					fmt.Fprintf(os.Stderr, "Warning: failed reading %s: %v\n", tfPath, readErr)
				}
				break
			}
		}
		_ = f.Close()
	}

	return types.LoadStepsResult{
		Steps:        steps,
		ScannedCount: len(transcriptFiles),
		BadLines:     badLines,
	}
}

func FormatOpencodeModel(rawModel any) string {
	if rawModel == nil {
		return ""
	}
	obj := rawModel
	if s, ok := obj.(string); ok {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return ""
		}
		if strings.HasPrefix(trimmed, "{") {
			var parsed map[string]any
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil && parsed != nil {
				obj = parsed
			} else {
				return strings.TrimSpace(strings.SplitN(trimmed, "#", 2)[0])
			}
		} else {
			return strings.TrimSpace(strings.SplitN(trimmed, "#", 2)[0])
		}
	}
	if rec, ok := obj.(map[string]any); ok {
		idStr := ""
		if rec["id"] != nil {
			idStr = fmt.Sprint(rec["id"])
		}
		mid := strings.TrimSpace(strings.SplitN(strings.TrimSpace(idStr), "#", 2)[0])
		pid := ""
		if rec["providerID"] != nil {
			pid = strings.TrimSpace(fmt.Sprint(rec["providerID"]))
		}
		if mid == "" {
			return ""
		}
		if strings.Contains(mid, "/") || pid == "" {
			return mid
		}
		return pid + "/" + mid
	}
	return ""
}

func LoadOpencodeSteps(opencodeDbPath string, pricingCfg types.PricingConfig) (types.LoadStepsResult, error) {
	empty := types.LoadStepsResult{Steps: []types.StepRecord{}}
	if opencodeDbPath == "" || !fileExists(opencodeDbPath) {
		return empty, nil
	}
	dsn, err := readonlySQLiteDSN(opencodeDbPath)
	if err != nil {
		return empty, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return empty, err
	}
	defer db.Close()

	tableRows, err := db.Query("SELECT name FROM sqlite_master WHERE type = 'table'")
	if err != nil {
		return empty, err
	}
	tables := map[string]bool{}
	for tableRows.Next() {
		var name string
		if err := tableRows.Scan(&name); err != nil {
			_ = tableRows.Close()
			return empty, err
		}
		tables[name] = true
	}
	if err := tableRows.Err(); err != nil {
		_ = tableRows.Close()
		return empty, err
	}
	_ = tableRows.Close()

	if !tables["session_v2"] {
		return empty, nil
	}

	jobParentMap := map[string]string{}
	if tables["job"] {
		jobRows, err := db.Query("SELECT child_session_id, session_id FROM job WHERE child_session_id IS NOT NULL")
		if err != nil {
			return empty, err
		}
		for jobRows.Next() {
			var childID, parentID sql.NullString
			if err := jobRows.Scan(&childID, &parentID); err != nil {
				_ = jobRows.Close()
				return empty, err
			}
			c := strings.TrimSpace(childID.String)
			p := strings.TrimSpace(parentID.String)
			if c != "" && p != "" {
				if _, exists := jobParentMap[c]; !exists {
					jobParentMap[c] = p
				}
			}
		}
		if err := jobRows.Err(); err != nil {
			_ = jobRows.Close()
			return empty, err
		}
		_ = jobRows.Close()
	}

	type rawOcSession struct {
		parentID         string
		slug             string
		title            string
		model            any
		tokensInput      int64
		tokensOutput     int64
		tokensReasoning  int64
		tokensCacheRead  int64
		tokensCacheWrite int64
		timeCreated      any
		timeUpdated      any
	}

	rawSessions := map[string]rawOcSession{}
	sessionOrder := []string{}
	sessRows, err := db.Query(`
		SELECT id, parent_id, slug, title, model,
		       tokens_input, tokens_output, tokens_reasoning,
		       tokens_cache_read, tokens_cache_write,
		       time_created, time_updated
		FROM session_v2
	`)
	if err != nil {
		return empty, err
	}
	for sessRows.Next() {
		var id string
		var parentID, slug, title sql.NullString
		var model, timeCreated, timeUpdated any
		var tIn, tOut, tReas, tCR, tCW any
		if err := sessRows.Scan(
			&id, &parentID, &slug, &title, &model,
			&tIn, &tOut, &tReas, &tCR, &tCW,
			&timeCreated, &timeUpdated,
		); err != nil {
			_ = sessRows.Close()
			return empty, err
		}
		effParent := strings.TrimSpace(parentID.String)
		if effParent == "" {
			effParent = strings.TrimSpace(jobParentMap[id])
		}
		if b, ok := model.([]byte); ok {
			model = string(b)
		}
		rawSessions[id] = rawOcSession{
			parentID:         effParent,
			slug:             strings.TrimSpace(slug.String),
			title:            strings.TrimSpace(title.String),
			model:            model,
			tokensInput:      anyToNonNegInt64(tIn),
			tokensOutput:     anyToNonNegInt64(tOut),
			tokensReasoning:  anyToNonNegInt64(tReas),
			tokensCacheRead:  anyToNonNegInt64(tCR),
			tokensCacheWrite: anyToNonNegInt64(tCW),
			timeCreated:      timeCreated,
			timeUpdated:      timeUpdated,
		}
		sessionOrder = append(sessionOrder, id)
	}
	if err := sessRows.Err(); err != nil {
		_ = sessRows.Close()
		return empty, err
	}
	_ = sessRows.Close()

	type ocMetaEntry struct {
		parentID         string
		depth            int
		isSubagent       bool
		title            string
		model            any
		tokensInput      int64
		tokensOutput     int64
		tokensReasoning  int64
		tokensCacheRead  int64
		tokensCacheWrite int64
		timeCreated      any
		timeUpdated      any
	}

	ocMeta := map[string]ocMetaEntry{}
	for _, sid := range sessionOrder {
		sdata := rawSessions[sid]
		depth := 0
		seen := map[string]bool{sid: true}
		cursorID := sdata.parentID
		ancestorTitle := ""
		for cursorID != "" && !seen[cursorID] {
			seen[cursorID] = true
			depth++
			parentRow, ok := rawSessions[cursorID]
			if !ok {
				break
			}
			if ancestorTitle == "" && parentRow.title != "" {
				ancestorTitle = parentRow.title
			}
			cursorID = parentRow.parentID
		}
		dispTitle := ""
		switch {
		case sdata.title != "":
			dispTitle = sdata.title
		case depth > 0 && ancestorTitle != "":
			dispTitle = "Subagent: " + ancestorTitle
		case depth > 0:
			dispTitle = fmt.Sprintf("Subagent (%s)", prefixBytes(sid, 12))
		case sdata.slug != "":
			dispTitle = fmt.Sprintf("Session (%s)", sdata.slug)
		default:
			dispTitle = fmt.Sprintf("Session (%s)", prefixBytes(sid, 12))
		}
		ocMeta[sid] = ocMetaEntry{
			parentID:         sdata.parentID,
			depth:            depth,
			isSubagent:       depth > 0 || sdata.parentID != "",
			title:            dispTitle,
			model:            sdata.model,
			tokensInput:      sdata.tokensInput,
			tokensOutput:     sdata.tokensOutput,
			tokensReasoning:  sdata.tokensReasoning,
			tokensCacheRead:  sdata.tokensCacheRead,
			tokensCacheWrite: sdata.tokensCacheWrite,
			timeCreated:      sdata.timeCreated,
			timeUpdated:      sdata.timeUpdated,
		}
	}

	steps := []types.StepRecord{}
	badLines := 0
	sessionsWithMsgs := map[string]bool{}

	if tables["session_message"] {
		msgRows, err := db.Query(`
			SELECT session_id, time_created, data
			FROM session_message
			WHERE type = 'assistant'
			ORDER BY time_created ASC, seq ASC
		`)
		if err != nil {
			return empty, err
		}
		for msgRows.Next() {
			var sessionID string
			var timeCreated any
			var data sql.NullString
			if err := msgRows.Scan(&sessionID, &timeCreated, &data); err != nil {
				_ = msgRows.Close()
				return empty, err
			}
			var obj map[string]any
			if err := json.Unmarshal([]byte(data.String), &obj); err != nil || obj == nil {
				badLines++
				continue
			}
			tokens, _ := obj["tokens"].(map[string]any)
			cache, _ := tokens["cache"].(map[string]any)
			rawIn := anyToNonNegInt64(tokens["input"])
			cacheRead := anyToNonNegInt64(cache["read"])
			cacheWrite := anyToNonNegInt64(cache["write"])
			rawOut := anyToNonNegInt64(tokens["output"])
			reasoning := anyToNonNegInt64(tokens["reasoning"])

			freshIn := rawIn + cacheWrite
			output := rawOut + reasoning
			if freshIn+cacheRead+output <= 0 {
				continue
			}

			tObj, _ := obj["time"].(map[string]any)
			rawTs := tObj["completed"]
			if rawTs == nil {
				rawTs = tObj["created"]
			}
			if rawTs == nil {
				rawTs = timeCreated
			}
			dt, ok := msToUTC(rawTs)
			if !ok {
				continue
			}

			sessionsWithMsgs[sessionID] = true
			sInfo, exists := ocMeta[sessionID]
			if !exists {
				sInfo = ocMetaEntry{
					title: fmt.Sprintf("Session (%s)", prefixBytes(sessionID, 12)),
				}
			}
			modelName := FormatOpencodeModel(obj["model"])
			if modelName == "" {
				modelName = FormatOpencodeModel(sInfo.model)
			}
			agentStr, _ := obj["agent"].(string)
			isCp := agentStr == "compaction" || isJSTruthy(obj["summary"])

			steps = append(steps, buildStep(stepParams{
				source:       types.SourceOpenCode,
				cid:          "oc:" + sessionID,
				displayID:    prefixBytes(sessionID, 12),
				dt:           dt,
				freshIn:      freshIn,
				cacheWrite:   cacheWrite,
				cacheRead:    cacheRead,
				output:       output,
				reasoning:    reasoning,
				isSubagent:   sInfo.isSubagent,
				depth:        sInfo.depth,
				title:        sInfo.title,
				isCheckpoint: isCp,
				isLabeled:    modelName != "",
				modelName:    modelName,
				pricingCfg:   pricingCfg,
			}))
		}
		if err := msgRows.Err(); err != nil {
			_ = msgRows.Close()
			return empty, err
		}
		_ = msgRows.Close()
	}

	for _, sid := range sessionOrder {
		if sessionsWithMsgs[sid] {
			continue
		}
		sInfo := ocMeta[sid]
		freshIn := sInfo.tokensInput + sInfo.tokensCacheWrite
		cacheRead := sInfo.tokensCacheRead
		output := sInfo.tokensOutput + sInfo.tokensReasoning
		if freshIn+cacheRead+output <= 0 {
			continue
		}
		rawTs := sInfo.timeUpdated
		if rawTs == nil {
			rawTs = sInfo.timeCreated
		}
		dt, ok := msToUTC(rawTs)
		if !ok {
			continue
		}
		modelName := FormatOpencodeModel(sInfo.model)
		steps = append(steps, buildStep(stepParams{
			source:       types.SourceOpenCode,
			cid:          "oc:" + sid,
			displayID:    prefixBytes(sid, 12),
			dt:           dt,
			freshIn:      freshIn,
			cacheWrite:   sInfo.tokensCacheWrite,
			cacheRead:    cacheRead,
			output:       output,
			reasoning:    sInfo.tokensReasoning,
			isSubagent:   sInfo.isSubagent,
			depth:        sInfo.depth,
			title:        sInfo.title,
			isCheckpoint: false,
			isLabeled:    modelName != "",
			modelName:    modelName,
			pricingCfg:   pricingCfg,
		}))
	}

	return types.LoadStepsResult{
		Steps:        steps,
		ScannedCount: len(ocMeta),
		BadLines:     badLines,
	}, nil
}
