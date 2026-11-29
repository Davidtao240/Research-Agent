package workbench

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"research-agent/internal/inference"
)

func wave4CHTTPRequest(t *testing.T, handler http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, "http://127.0.0.1"+target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}

func wave4CRunComparisonTask(t *testing.T, handler http.Handler, projectID, csvPath, csvContent, instruction string) (WorkspaceFile, Task) {
	t.Helper()
	saveBody, _ := json.Marshal(map[string]any{
		"path":    csvPath,
		"content": csvContent,
	})
	saveRes := wave4CHTTPRequest(t, handler, http.MethodPut, projectsPath+"/"+projectID+"/files/text", string(saveBody))
	if saveRes.Code != http.StatusCreated && saveRes.Code != http.StatusOK {
		t.Fatalf("save csv failed: %d %s", saveRes.Code, saveRes.Body.String())
	}
	var csvFile WorkspaceFile
	if err := json.Unmarshal(saveRes.Body.Bytes(), &csvFile); err != nil {
		t.Fatal(err)
	}

	proposeBody, _ := json.Marshal(map[string]any{
		"requestId":       "propose-" + csvFile.VersionID,
		"kind":            experimentComparisonTask,
		"instruction":     instruction,
		"inputVersionIds": []string{csvFile.VersionID},
	})
	propRes := wave4CHTTPRequest(t, handler, http.MethodPost, projectsPath+"/"+projectID+"/tasks", string(proposeBody))
	if propRes.Code != http.StatusCreated {
		t.Fatalf("propose comparison failed: %d %s", propRes.Code, propRes.Body.String())
	}
	var task Task
	if err := json.Unmarshal(propRes.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}

	confirmBody, _ := json.Marshal(map[string]any{
		"requestId":        "confirm-" + task.TaskID,
		"expectedRevision": task.Revision,
	})
	confRes := wave4CHTTPRequest(t, handler, http.MethodPost, projectsPath+"/"+projectID+"/tasks/"+task.TaskID+"/confirm", string(confirmBody))
	if confRes.Code != http.StatusAccepted && confRes.Code != http.StatusOK {
		t.Fatalf("confirm comparison failed: %d %s", confRes.Code, confRes.Body.String())
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pollRes := wave4CHTTPRequest(t, handler, http.MethodGet, projectsPath+"/"+projectID+"/tasks/"+task.TaskID, "")
		if pollRes.Code != http.StatusOK {
			t.Fatalf("poll task failed: %d %s", pollRes.Code, pollRes.Body.String())
		}
		if err := json.Unmarshal(pollRes.Body.Bytes(), &task); err != nil {
			t.Fatal(err)
		}
		if task.Status == taskSucceeded || task.Status == taskFailed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if task.Status != taskSucceeded {
		t.Fatalf("comparison task did not succeed: %+v", task)
	}
	return csvFile, task
}

func TestWave4CMultiChartSVGExport(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	proj, _, err := store.createProject(ctx, createProjectInput{RequestID: "w4c-plot", Title: "多图型导出项目", TemplateID: "experiment"})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(store, nil, HandlerConfig{})
	csvFile, task := wave4CRunComparisonTask(t, handler, proj.ProjectID, "data/metrics.csv", "baseline,variant\n10,14\n20,25\n30,\n", "多图型测试计算")

	basePlotPath := projectsPath + "/" + proj.ProjectID + "/tasks/" + task.TaskID + "/artifact/plot"

	// 1. Default scatter plot via /plot.svg and /plot
	for _, target := range []string{basePlotPath + ".svg", basePlotPath, basePlotPath + "?chart=scatter"} {
		res := wave4CHTTPRequest(t, handler, http.MethodGet, target, "")
		if res.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", target, res.Code, res.Body.String())
		}
		if !strings.HasPrefix(res.Header().Get("Content-Type"), "image/svg+xml") {
			t.Fatalf("%s unexpected content-type: %s", target, res.Header().Get("Content-Type"))
		}
		if res.Header().Get("X-Source-SHA256") != csvFile.SHA256 || res.Header().Get("X-Source-Version-ID") != csvFile.VersionID {
			t.Fatalf("%s missing source headers: sha=%s ver=%s", target, res.Header().Get("X-Source-SHA256"), res.Header().Get("X-Source-Version-ID"))
		}
		body := res.Body.String()
		for _, want := range []string{"<svg", "renderer=paired-scatter-v1", csvFile.VersionID, csvFile.SHA256, "<circle"} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s svg missing %q", target, want)
			}
		}
	}

	// 2. Bar chart (?chart=bar)
	barRes := wave4CHTTPRequest(t, handler, http.MethodGet, basePlotPath+"?chart=bar", "")
	if barRes.Code != http.StatusOK {
		t.Fatalf("bar chart returned %d: %s", barRes.Code, barRes.Body.String())
	}
	if barRes.Header().Get("X-Source-SHA256") != csvFile.SHA256 || barRes.Header().Get("X-Source-Version-ID") != csvFile.VersionID {
		t.Fatalf("bar chart source headers mismatch")
	}
	barSVG := barRes.Body.String()
	for _, want := range []string{
		"<svg",
		"renderer=paired-bar-v1",
		"基线与方案均值柱状对比图",
		`data-series="baselineMean"`,
		`data-series="variantMean"`,
		"15",
		"19.5",
		"4.5",
		"平均差",
		csvFile.VersionID,
		csvFile.SHA256,
	} {
		if !strings.Contains(barSVG, want) {
			t.Fatalf("bar svg missing %q:\n%s", want, barSVG)
		}
	}

	// 3. Line chart (?chart=line)
	lineRes := wave4CHTTPRequest(t, handler, http.MethodGet, basePlotPath+"?chart=line", "")
	if lineRes.Code != http.StatusOK {
		t.Fatalf("line chart returned %d: %s", lineRes.Code, lineRes.Body.String())
	}
	if lineRes.Header().Get("X-Source-SHA256") != csvFile.SHA256 || lineRes.Header().Get("X-Source-Version-ID") != csvFile.VersionID {
		t.Fatalf("line chart source headers mismatch")
	}
	lineSVG := lineRes.Body.String()
	for _, want := range []string{
		"<svg",
		"renderer=paired-line-v1",
		"基线与方案趋势折线对比图",
		"<polyline",
		`data-series="baseline"`,
		`data-series="variant"`,
		"第 2 行",
		"第 3 行",
		"坐标范围",
		csvFile.VersionID,
		csvFile.SHA256,
	} {
		if !strings.Contains(lineSVG, want) {
			t.Fatalf("line svg missing %q:\n%s", want, lineSVG)
		}
	}

	// 4. Invalid chart parameter returns 400
	badRes := wave4CHTTPRequest(t, handler, http.MethodGet, basePlotPath+"?chart=pie", "")
	if badRes.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid chart type, got %d: %s", badRes.Code, badRes.Body.String())
	}
}

func TestWave4CPaperCheckCrossChecksComparisonEvidence(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	proj, _, err := store.createProject(ctx, createProjectInput{RequestID: "w4c-check", Title: "数字交叉核对项目", TemplateID: "paper"})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(store, nil, HandlerConfig{})
	// baselineMean = 15, variantMean = 20, meanDifference = 5
	csvV1, task := wave4CRunComparisonTask(t, handler, proj.ProjectID, "data/eval.csv", "baseline,variant\n10,14\n20,26\n", "主实验配对计算")

	lineMatch := "方案均值稳定在 20.0，显著优于基线。"
	lineMismatch := "平均差宣称为 9.9，需要人工复核。"
	lineRounded := "基线均值约 15.00，作为对照基准。"
	manuscript := strings.Join([]string{
		"# 实验验证稿件",
		"",
		"## 摘要",
		"本稿件用于核对配对实验指标与正文数字一致性。",
		"",
		lineMatch,    // line 6
		lineMismatch, // line 7
		lineRounded,  // line 8
		"",
		"## 引言",
		"背景介绍与实验设定。",
		"",
		"## 方法",
		"实验记录见配对指标任务。",
		"",
		"## 结论",
		"结论与后续复核说明。",
		"",
		"## 局限",
		"样本有限。",
		"",
		"## AI 使用披露",
		"本文仅用于确定性核对测试。",
	}, "\n")

	msSaveBody, _ := json.Marshal(map[string]any{
		"path":    "paper/draft.md",
		"content": manuscript,
	})
	msRes := wave4CHTTPRequest(t, handler, http.MethodPut, projectsPath+"/"+proj.ProjectID+"/files/text", string(msSaveBody))
	if msRes.Code != http.StatusCreated && msRes.Code != http.StatusOK {
		t.Fatalf("save manuscript failed: %d %s", msRes.Code, msRes.Body.String())
	}
	var msFile WorkspaceFile
	if err := json.Unmarshal(msRes.Body.Bytes(), &msFile); err != nil {
		t.Fatal(err)
	}

	linkSelection := func(snippet, metric string) {
		t.Helper()
		start := strings.Index(manuscript, snippet)
		if start < 0 {
			t.Fatalf("snippet not found: %s", snippet)
		}
		body, _ := json.Marshal(map[string]any{
			"taskId":    task.TaskID,
			"metric":    metric,
			"startByte": start,
			"endByte":   start + len(snippet),
		})
		res := wave4CHTTPRequest(t, handler, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/files/versions/"+msFile.VersionID+"/comparison-links", string(body))
		if res.Code != http.StatusCreated && res.Code != http.StatusOK {
			t.Fatalf("link evidence %s failed: %d %s", metric, res.Code, res.Body.String())
		}
	}
	linkSelection(lineMatch, "variantMean")
	linkSelection(lineMismatch, "meanDifference")
	linkSelection(lineRounded, "baselineMean")

	// Check 1: Before CSV update -> mismatch warning at line 7 only, no source_changed warning
	checkRes1 := wave4CHTTPRequest(t, handler, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/files/versions/"+msFile.VersionID+"/check", `{"stage":"final"}`)
	if checkRes1.Code != http.StatusOK {
		t.Fatalf("paper check 1 failed: %d %s", checkRes1.Code, checkRes1.Body.String())
	}
	var report1 paperCheckReport
	if err := json.Unmarshal(checkRes1.Body.Bytes(), &report1); err != nil {
		t.Fatal(err)
	}
	var mismatchLines, changedLines []int
	for _, d := range report1.Diagnostics {
		if d.Rule == "evidence_number_mismatch" {
			if d.Severity != "warning" {
				t.Fatalf("expected warning severity for mismatch, got %+v", d)
			}
			mismatchLines = append(mismatchLines, d.Line)
		}
		if d.Rule == "evidence_source_changed" {
			changedLines = append(changedLines, d.Line)
		}
	}
	if len(mismatchLines) != 1 || mismatchLines[0] != 7 {
		t.Fatalf("expected mismatch diagnostic only at line 7, got %v (all=%+v)", mismatchLines, report1.Diagnostics)
	}
	if len(changedLines) != 0 {
		t.Fatalf("expected no source_changed before CSV update, got %v", changedLines)
	}

	// Update CSV to v2 -> triggers source_changed warnings on lines 6, 7, 8
	csvV2Body, _ := json.Marshal(map[string]any{
		"path":       "data/eval.csv",
		"content":    "baseline,variant\n10,16\n20,28\n",
		"baseSha256": csvV1.SHA256,
	})
	csvV2Res := wave4CHTTPRequest(t, handler, http.MethodPut, projectsPath+"/"+proj.ProjectID+"/files/text", string(csvV2Body))
	if csvV2Res.Code != http.StatusCreated && csvV2Res.Code != http.StatusOK {
		t.Fatalf("update csv v2 failed: %d %s", csvV2Res.Code, csvV2Res.Body.String())
	}

	checkRes2 := wave4CHTTPRequest(t, handler, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/files/versions/"+msFile.VersionID+"/check", `{"stage":"final"}`)
	if checkRes2.Code != http.StatusOK {
		t.Fatalf("paper check 2 failed: %d %s", checkRes2.Code, checkRes2.Body.String())
	}
	var report2 paperCheckReport
	if err := json.Unmarshal(checkRes2.Body.Bytes(), &report2); err != nil {
		t.Fatal(err)
	}
	changedLines = nil
	for _, d := range report2.Diagnostics {
		if d.Rule == "evidence_source_changed" {
			if d.Severity != "warning" {
				t.Fatalf("expected warning severity for source_changed, got %+v", d)
			}
			changedLines = append(changedLines, d.Line)
		}
	}
	if len(changedLines) != 3 || changedLines[0] != 6 || changedLines[1] != 7 || changedLines[2] != 8 {
		t.Fatalf("expected source_changed warnings on lines [6 7 8], got %v (all=%+v)", changedLines, report2.Diagnostics)
	}
}

func TestWave4CProjectMemoryExperimentLogs(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	projA, _, err := store.createProject(ctx, createProjectInput{RequestID: "w4c-mem-a", Title: "实验记录项目A", TemplateID: "experiment"})
	if err != nil {
		t.Fatal(err)
	}
	projB, _, err := store.createProject(ctx, createProjectInput{RequestID: "w4c-mem-b", Title: "隔离项目B", TemplateID: "experiment"})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(store, nil, HandlerConfig{})
	csvFile, compTask := wave4CRunComparisonTask(t, handler, projA.ProjectID, "data/run.csv", "baseline,variant\n2,5\n4,7\n", "项目A配对均值计算")
	_, _ = wave4CRunComparisonTask(t, handler, projB.ProjectID, "data/other.csv", "baseline,variant\n1,2\n", "项目B计算不应泄漏")

	// Insert a succeeded and a failed restricted script run for project A, plus one for project B
	scriptSHA := strings.Repeat("a", 64)
	inputSHA := strings.Repeat("b", 64)
	if _, err := store.db.ExecContext(ctx, `INSERT INTO script_runs (
		run_id, project_id, request_id, script_version_id, script_path, script_sha256,
		input_version_id, input_path, input_sha256, timeout_seconds, status, phase, exit_code,
		created_at, started_at, finished_at
	) VALUES
		('scr-ok-1', ?, 'req-s1', 'sv1', 'scripts/analyze.py', ?, 'iv1', 'data/run.csv', ?, 10, 'SUCCEEDED', '已完成', 0, '2026-11-29T10:00:00Z', '2026-11-29T10:00:01Z', '2026-11-29T10:00:05Z'),
		('scr-fail-1', ?, 'req-s2', 'sv2', 'scripts/broken.py', ?, '', '', '', 10, 'FAILED', '执行失败', 2, '2026-11-29T10:01:00Z', '2026-11-29T10:01:01Z', '2026-11-29T10:01:03Z'),
		('scr-other', ?, 'req-sb', 'svb', 'scripts/other.py', ?, '', '', '', 10, 'SUCCEEDED', '已完成', 0, '2026-11-29T10:02:00Z', '2026-11-29T10:02:01Z', '2026-11-29T10:02:02Z')`,
		projA.ProjectID, scriptSHA, inputSHA,
		projA.ProjectID, scriptSHA,
		projB.ProjectID, scriptSHA); err != nil {
		t.Fatal(err)
	}

	res := wave4CHTTPRequest(t, handler, http.MethodGet, projectsPath+"/"+projA.ProjectID+"/memory-summary", "")
	if res.Code != http.StatusOK {
		t.Fatalf("memory-summary failed: %d %s", res.Code, res.Body.String())
	}
	var summary ProjectMemorySummary
	if err := json.Unmarshal(res.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.ExperimentLogs) != 3 {
		t.Fatalf("expected 3 experimentLogs for project A, got %d: %+v", len(summary.ExperimentLogs), summary.ExperimentLogs)
	}
	foundComp, foundScriptOK, foundScriptFail := false, false, false
	for _, entry := range summary.ExperimentLogs {
		if entry.ID == "scr-other" || strings.Contains(entry.Title, "项目B") {
			t.Fatalf("project B record leaked into project A memory-summary: %+v", entry)
		}
		switch entry.ID {
		case compTask.TaskID:
			foundComp = true
			if entry.Kind != "comparison" || entry.Status != taskSucceeded || entry.InputSHA256 != csvFile.SHA256 || !strings.Contains(entry.Metric, "平均差 3") {
				t.Fatalf("unexpected comparison log entry: %+v", entry)
			}
		case "scr-ok-1":
			foundScriptOK = true
			if entry.Kind != "script" || entry.Status != scriptStatusSucceeded || entry.InputSHA256 != inputSHA || entry.ExitCode == nil || *entry.ExitCode != 0 {
				t.Fatalf("unexpected succeeded script log entry: %+v", entry)
			}
		case "scr-fail-1":
			foundScriptFail = true
			if entry.Kind != "script" || entry.Status != scriptStatusFailed || entry.InputSHA256 != scriptSHA || entry.ExitCode == nil || *entry.ExitCode != 2 {
				t.Fatalf("unexpected failed script log entry: %+v", entry)
			}
		}
	}
	if !foundComp || !foundScriptOK || !foundScriptFail {
		t.Fatalf("missing expected experiment log entries: comp=%v ok=%v fail=%v", foundComp, foundScriptOK, foundScriptFail)
	}
}

func TestWave4CWorkflowEvidenceTaskIDsInjectionAndIsolation(t *testing.T) {
	ctx := t.Context()
	var mu sync.Mutex
	var capturedPrompts []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []inference.Message `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		if len(req.Messages) > 0 {
			capturedPrompts = append(capturedPrompts, req.Messages[len(req.Messages)-1].Content)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"# 实验计划输出\\n已引用配对回执。\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()

	model, err := inference.New(inference.Config{BaseURL: upstream.URL, Model: "fixture-model"})
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	projA, _, err := store.createProject(ctx, createProjectInput{RequestID: "w4c-wf-a", Title: "衔接实验项目A", TemplateID: "experiment"})
	if err != nil {
		t.Fatal(err)
	}
	projB, _, err := store.createProject(ctx, createProjectInput{RequestID: "w4c-wf-b", Title: "隔离实验项目B", TemplateID: "experiment"})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(store, nil, HandlerConfig{Model: model})
	csvA, taskA := wave4CRunComparisonTask(t, handler, projA.ProjectID, "data/ab.csv", "baseline,variant\n100,125\n200,235\n", "核心消融配对实验")
	_, taskB := wave4CRunComparisonTask(t, handler, projB.ProjectID, "data/b.csv", "baseline,variant\n1,2\n", "项目B配对实验")

	wfPath := projectsPath + "/" + projA.ProjectID + "/workflow"

	// 1. Cross-project evidenceTaskId must be rejected with 422 INVALID_EVIDENCE_TASK
	crossBody, _ := json.Marshal(map[string]any{
		"requestId":       "wf-cross-1",
		"checkpoints":     true,
		"evidenceTaskIds": []string{taskB.TaskID},
	})
	crossRes := wave4CHTTPRequest(t, handler, http.MethodPost, wfPath, string(crossBody))
	if crossRes.Code != http.StatusUnprocessableEntity || !strings.Contains(crossRes.Body.String(), "INVALID_EVIDENCE_TASK") {
		t.Fatalf("expected 422 INVALID_EVIDENCE_TASK for cross-project task, got %d: %s", crossRes.Code, crossRes.Body.String())
	}

	// 2. Duplicate evidenceTaskIds must be rejected with 422 INVALID_EVIDENCE_TASK
	dupBody, _ := json.Marshal(map[string]any{
		"requestId":       "wf-dup-1",
		"checkpoints":     true,
		"evidenceTaskIds": []string{taskA.TaskID, taskA.TaskID},
	})
	dupRes := wave4CHTTPRequest(t, handler, http.MethodPost, wfPath, string(dupBody))
	if dupRes.Code != http.StatusUnprocessableEntity || !strings.Contains(dupRes.Body.String(), "INVALID_EVIDENCE_TASK") {
		t.Fatalf("expected 422 INVALID_EVIDENCE_TASK for duplicate task ids, got %d: %s", dupRes.Code, dupRes.Body.String())
	}

	// 3. Valid evidenceTaskIds from current project succeeds and pins snapshot into run + model prompt
	startBody, _ := json.Marshal(map[string]any{
		"requestId":       "wf-valid-1",
		"checkpoints":     true,
		"evidenceTaskIds": []string{taskA.TaskID},
	})
	startRes := wave4CHTTPRequest(t, handler, http.MethodPost, wfPath, string(startBody))
	if startRes.Code != http.StatusCreated {
		t.Fatalf("expected 201 starting workflow with evidenceTaskIds, got %d: %s", startRes.Code, startRes.Body.String())
	}
	var run WorkflowRun
	if err := json.Unmarshal(startRes.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	if len(run.EvidenceTasks) != 1 || run.EvidenceTasks[0].TaskID != taskA.TaskID || run.EvidenceTasks[0].InputSHA256 != csvA.SHA256 || run.EvidenceTasks[0].MeanDifference != "30" {
		t.Fatalf("unexpected frozen evidenceTasks in WorkflowRun: %+v", run.EvidenceTasks)
	}

	// Idempotent replay with same requestId returns 200 and same runId
	replayRes := wave4CHTTPRequest(t, handler, http.MethodPost, wfPath, string(startBody))
	if replayRes.Code != http.StatusOK {
		t.Fatalf("expected 200 on idempotent replay, got %d: %s", replayRes.Code, replayRes.Body.String())
	}
	// Conflicting replay (same requestId without evidenceTaskIds) returns 409
	conflictBody, _ := json.Marshal(map[string]any{
		"requestId":   "wf-valid-1",
		"checkpoints": true,
	})
	conflictRes := wave4CHTTPRequest(t, handler, http.MethodPost, wfPath, string(conflictBody))
	if conflictRes.Code != http.StatusConflict {
		t.Fatalf("expected 409 on conflicting evidenceTaskIds replay, got %d: %s", conflictRes.Code, conflictRes.Body.String())
	}

	// Wait for step 1 to reach checkpoint and verify model prompt received pinned evidence summary
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		poll := wave4CHTTPRequest(t, handler, http.MethodGet, wfPath, "")
		if poll.Code == http.StatusOK && strings.Contains(poll.Body.String(), `"WAITING_CHECKPOINT"`) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	prompts := append([]string(nil), capturedPrompts...)
	mu.Unlock()
	if len(prompts) == 0 {
		t.Fatalf("expected model to be invoked for workflow step 1")
	}
	for _, want := range []string{taskA.TaskID, "核心消融配对实验", "data/ab.csv", csvA.VersionID, csvA.SHA256, "基线均值 150", "方案均值 180", "平均差 30"} {
		if !strings.Contains(prompts[0], want) {
			t.Fatalf("workflow prompt missing pinned evidence receipt %q:\n%s", want, prompts[0])
		}
	}
}
