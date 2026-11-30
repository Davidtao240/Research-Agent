package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"research-agent/internal/inference"
)

func newBudgetTestModel(t *testing.T) *inference.Client {
	t.Helper()
	model, _ := startFixtureModelServer(t, func(call int, body []byte) (int, string) {
		return http.StatusOK, `{"replacement":"refined","reason":"ok"}`
	})
	return model
}

func TestModelRunBudgetAllEntrypointsAndUnifiedCounting(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	proj, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "budget-proj-1",
		Title:      "全入口模型上限测试项目",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := store.saveWorkspaceDocument(ctx, proj.ProjectID, "paper/draft.md", "", "# Title\n\nThis is a sample paragraph for editing and review.\n")
	if err != nil {
		t.Fatal(err)
	}
	// Save a tiny valid PNG material for image review tests.
	pngBytes := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
		0x00, 0x00, 0x00, 0x0a, 'I', 'D', 'A', 'T',
		0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
		0x0d, 0x0a, 0x2d, 0xb4,
		0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82,
	}
	material, _, err := store.saveMaterial(ctx, proj.ProjectID, "figure.png", bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatal(err)
	}

	model := newBudgetTestModel(t)
	handler := NewHandler(store, nil, HandlerConfig{
		Model:             model,
		ImageModelName:    "img-model",
		ImageModelQuality: "medium",
		VisionModelName:   "vision-model",
	})

	callAPI := func(method, path, body string, want int, out any) {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, res.Code, want, res.Body)
		}
		if out != nil {
			if err := json.Unmarshal(res.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Set maxModelRuns = 1.
	var updated Project
	callAPI(http.MethodPatch, projectsPath+"/"+proj.ProjectID,
		`{"requestId":"set-max-1","expectedRevision":1,"maxModelRuns":1}`,
		http.StatusOK, &updated)
	if updated.MaxModelRuns != 1 || updated.ModelRunsUsed != 0 {
		t.Fatalf("unexpected project state: %+v", updated)
	}

	// Proposing a standalone task should NOT consume model run budget yet.
	var proposed Task
	callAPI(http.MethodPost, projectsPath+"/"+proj.ProjectID+"/tasks",
		`{"requestId":"prop-1","instruction":"整理实验思路"}`,
		http.StatusCreated, &proposed)
	var inspected Project
	callAPI(http.MethodGet, projectsPath+"/"+proj.ProjectID, "", http.StatusOK, &inspected)
	if inspected.ModelRunsUsed != 0 {
		t.Fatalf("proposed task must not count toward modelRunsUsed, got %d", inspected.ModelRunsUsed)
	}

	// Consume the 1 allowed model run via selection edit.
	startIdx := strings.Index(doc.Content, "sample paragraph")
	endIdx := startIdx + len("sample paragraph")
	callAPI(http.MethodPost,
		fmt.Sprintf("%s/%s/files/versions/%s/edits", projectsPath, proj.ProjectID, doc.VersionID),
		fmt.Sprintf(`{"requestId":"edit-1","startByte":%d,"endByte":%d,"instruction":"润色这段文字"}`, startIdx, endIdx),
		http.StatusAccepted, nil)

	callAPI(http.MethodGet, projectsPath+"/"+proj.ProjectID, "", http.StatusOK, &inspected)
	if inspected.ModelRunsUsed != 1 {
		t.Fatalf("expected modelRunsUsed=1 after selection edit (no double-counting), got %d", inspected.ModelRunsUsed)
	}

	assertBudgetBlocked := func(name, method, path, body string) {
		t.Helper()
		var errResp struct{ Error apiError }
		callAPI(method, path, body, http.StatusTooManyRequests, &errResp)
		if errResp.Error.Code != "MODEL_RUN_BUDGET_EXCEEDED" {
			t.Fatalf("%s: expected MODEL_RUN_BUDGET_EXCEEDED, got %+v", name, errResp)
		}
	}

	// Verify ALL model-invoking entrypoints are blocked with 429 MODEL_RUN_BUDGET_EXCEEDED:
	assertBudgetBlocked("turn", http.MethodPost,
		projectsPath+"/"+proj.ProjectID+"/turns",
		`{"requestId":"turn-blocked","text":"测试超限"}`)

	assertBudgetBlocked("workflow", http.MethodPost,
		projectsPath+"/"+proj.ProjectID+"/workflow",
		`{"requestId":"wf-blocked","checkpoints":false}`)

	assertBudgetBlocked("standalone-task-confirm", http.MethodPost,
		fmt.Sprintf("%s/%s/tasks/%s/confirm", projectsPath, proj.ProjectID, proposed.TaskID),
		fmt.Sprintf(`{"requestId":"confirm-blocked","expectedRevision":%d}`, proposed.Revision))

	assertBudgetBlocked("selection-edit", http.MethodPost,
		fmt.Sprintf("%s/%s/files/versions/%s/edits", projectsPath, proj.ProjectID, doc.VersionID),
		fmt.Sprintf(`{"requestId":"edit-blocked","startByte":%d,"endByte":%d,"instruction":"再次润色"}`, startIdx, endIdx))

	assertBudgetBlocked("manuscript-review", http.MethodPost,
		fmt.Sprintf("%s/%s/files/versions/%s/reviews", projectsPath, proj.ProjectID, doc.VersionID),
		`{"target":"Nature Communications"}`)

	assertBudgetBlocked("automatic-review", http.MethodPost,
		fmt.Sprintf("%s/%s/files/versions/%s/automatic-reviews", projectsPath, proj.ProjectID, doc.VersionID),
		`{"requestId":"auto-rev-blocked","target":"NeurIPS","maxRounds":2,"targetScore":8}`)

	assertBudgetBlocked("image-generation", http.MethodPost,
		projectsPath+"/"+proj.ProjectID+"/image-generations",
		`{"requestId":"img-gen-blocked","prompt":"科研架构图","size":"1024x1024"}`)

	assertBudgetBlocked("image-review", http.MethodPost,
		fmt.Sprintf("%s/%s/materials/%s/image-review", projectsPath, proj.ProjectID, material.MaterialID),
		`{"requestId":"img-rev-blocked"}`)

	// Seed a finding-linked applied selection edit so we can verify finding recheck is also blocked.
	if _, err := store.db.ExecContext(ctx, `INSERT INTO tasks (project_id, task_id, instruction, status, created_at, queued_seq, selection_edit, markdown)
		VALUES (?, 'edit-for-recheck', 'fix', 'SUCCEEDED', '2026-01-01T00:00:00.000000000Z', 1, 1, '{"replacement":"refined","reason":"ok"}')`, proj.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO selection_edits (project_id, task_id, request_id, source_version_id, start_byte, end_byte, original, applied_version_id, review_id, finding_number)
		VALUES (?, 'edit-for-recheck', 'req-edit-for-recheck', ?, ?, ?, 'sample paragraph', ?, 'rev-1', 1)`,
		proj.ProjectID, doc.VersionID, startIdx, endIdx, doc.VersionID); err != nil {
		t.Fatal(err)
	}
	assertBudgetBlocked("finding-recheck", http.MethodPost,
		fmt.Sprintf("%s/%s/files/versions/%s/edits/edit-for-recheck/recheck", projectsPath, proj.ProjectID, doc.VersionID),
		`{"requestId":"recheck-blocked"}`)

	// Raise maxModelRuns via PATCH -> new runs should proceed immediately!
	callAPI(http.MethodPatch, projectsPath+"/"+proj.ProjectID,
		`{"requestId":"raise-max-10","expectedRevision":2,"maxModelRuns":10}`,
		http.StatusOK, &updated)
	if updated.MaxModelRuns != 10 {
		t.Fatalf("expected maxModelRuns=10, got %d", updated.MaxModelRuns)
	}

	// Now confirming the previously blocked standalone task succeeds!
	callAPI(http.MethodPost,
		fmt.Sprintf("%s/%s/tasks/%s/confirm", projectsPath, proj.ProjectID, proposed.TaskID),
		fmt.Sprintf(`{"requestId":"confirm-allowed","expectedRevision":%d}`, proposed.Revision),
		http.StatusAccepted, nil)

	// Image generation also succeeds now!
	callAPI(http.MethodPost,
		projectsPath+"/"+proj.ProjectID+"/image-generations",
		`{"requestId":"img-gen-allowed","prompt":"科研架构图","size":"1024x1024"}`,
		http.StatusAccepted, nil)
}

func TestModelRunBudgetConcurrentEnforcement(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	proj, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "budget-conc-1",
		Title:      "并发模型上限测试",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := store.saveWorkspaceDocument(ctx, proj.ProjectID, "paper/draft.md", "", "# Title\n\nConcurrent paragraph text.\n")
	if err != nil {
		t.Fatal(err)
	}
	model := newBudgetTestModel(t)
	handler := NewHandler(store, nil, HandlerConfig{Model: model})

	// Set maxModelRuns = 1.
	patchReq := httptest.NewRequest(http.MethodPatch, "http://127.0.0.1"+projectsPath+"/"+proj.ProjectID,
		strings.NewReader(`{"requestId":"set-conc-max-1","expectedRevision":1,"maxModelRuns":1}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchRes := httptest.NewRecorder()
	handler.ServeHTTP(patchRes, patchReq)
	if patchRes.Code != http.StatusOK {
		t.Fatalf("patch failed: %d %s", patchRes.Code, patchRes.Body)
	}

	startIdx := strings.Index(doc.Content, "Concurrent paragraph")
	endIdx := startIdx + len("Concurrent paragraph")

	const workers = 6
	var wg sync.WaitGroup
	codes := make([]int, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"requestId":"conc-edit-%d","startByte":%d,"endByte":%d,"instruction":"并发润色 %d"}`, idx, startIdx, endIdx, idx)
			req := httptest.NewRequest(http.MethodPost,
				fmt.Sprintf("http://127.0.0.1%s/%s/files/versions/%s/edits", projectsPath, proj.ProjectID, doc.VersionID),
				strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			codes[idx] = res.Code
		}(i)
	}
	wg.Wait()

	accepted, blocked := 0, 0
	for _, code := range codes {
		switch code {
		case http.StatusAccepted:
			accepted++
		case http.StatusTooManyRequests:
			blocked++
		default:
			t.Fatalf("unexpected status code in concurrent budget test: %d (all=%v)", code, codes)
		}
	}
	if accepted != 1 || blocked != workers-1 {
		t.Fatalf("expected exactly 1 accepted and %d blocked, got accepted=%d blocked=%d (codes=%v)", workers-1, accepted, blocked, codes)
	}
	used, err := projectModelRunsUsed(ctx, store.db, proj.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if used != 1 {
		t.Fatalf("expected final modelRunsUsed=1, got %d", used)
	}
}
