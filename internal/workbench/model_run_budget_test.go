package workbench

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"research-agent/internal/inference"
)

func newBudgetTestModel(t *testing.T) (*inference.Client, *atomic.Int32) {
	t.Helper()
	return startFixtureModelServer(t, func(call int, body []byte) (int, string) {
		return http.StatusOK, `{"replacement":"refined","reason":"ok"}`
	})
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

	model, calls := newBudgetTestModel(t)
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

	store.tasks.wg.Wait()
	callAPI(http.MethodGet, projectsPath+"/"+proj.ProjectID, "", http.StatusOK, &inspected)
	if inspected.ModelRunsUsed != 1 || calls.Load() != 1 {
		t.Fatalf("selection edit used %d times, upstream received %d calls", inspected.ModelRunsUsed, calls.Load())
	}
	callAPI(http.MethodPost, modelConnectionPath+"/test", `{}`, http.StatusOK, nil)
	callAPI(http.MethodGet, projectsPath+"/"+proj.ProjectID, "", http.StatusOK, &inspected)
	if inspected.ModelRunsUsed != 1 || calls.Load() != 2 {
		t.Fatalf("connection check changed budget usage: used %d, upstream received %d", inspected.ModelRunsUsed, calls.Load())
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
	if _, err := store.db.ExecContext(ctx, `UPDATE projects SET max_model_runs = 1 WHERE project_id = ?`, proj.ProjectID); err != nil {
		t.Fatal(err)
	}
	model, calls := newBudgetTestModel(t)
	var queued []Task
	for i := range 3 {
		task, _, err := store.applyTaskRequest(ctx, taskRequest{ProjectID: proj.ProjectID, Action: proposeTask,
			RequestID: fmt.Sprintf("propose-%d", i), Instruction: "整理实验思路"}, true)
		if err != nil {
			t.Fatal(err)
		}
		task, _, err = store.applyTaskRequest(ctx, taskRequest{ProjectID: proj.ProjectID, Action: confirmTask,
			RequestID: fmt.Sprintf("confirm-%d", i), TaskID: task.TaskID, ExpectedRevision: task.Revision}, true)
		if err != nil || task.Status != taskQueued {
			t.Fatalf("queue task %d: %+v (%v)", i, task, err)
		}
		queued = append(queued, task)
	}
	cancelled := queued[2]
	if task, _, err := store.applyTaskRequest(ctx, taskRequest{ProjectID: proj.ProjectID, Action: cancelTask,
		RequestID: "cancel-before-dispatch", TaskID: cancelled.TaskID, ExpectedRevision: cancelled.Revision}, true); err != nil || task.Status != taskCancelled {
		t.Fatalf("cancel before dispatch: %+v (%v)", task, err)
	}
	turn, project, created, err := store.beginTurn(ctx, proj.ProjectID, sendTurnInput{RequestID: "turn", Text: "概括研究方向"}, model)
	if err != nil || !created {
		t.Fatalf("begin competing turn: %+v (%v)", turn, err)
	}
	if used, err := projectModelRunsUsed(ctx, store.db, proj.ProjectID); used != 0 || err != nil {
		t.Fatalf("usage before dispatch = %d (%v)", used, err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		(conversation{store: store}).reply(ctx, model, project, turn)
	}()
	store.kickTaskQueue(proj.ProjectID, model)
	wg.Wait()
	store.tasks.wg.Wait()
	used, err := projectModelRunsUsed(ctx, store.db, proj.ProjectID)
	if err != nil || used != 1 || calls.Load() != 1 {
		t.Fatalf("racing turn and tasks used %d, upstream received %d (%v)", used, calls.Load(), err)
	}
	// The second queued task always loses and can be confirmed again in place.
	paused, err := lookupTask(ctx, store.db, proj.ProjectID, queued[1].TaskID)
	if err != nil || paused.Status != taskProposed || !strings.Contains(paused.Message, modelRunBudgetMessage) {
		t.Fatalf("expected task to await confirmation after raising the cap: %+v (%v)", paused, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE projects SET max_model_runs = 2 WHERE project_id = ?`, proj.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.applyTaskRequest(ctx, taskRequest{ProjectID: proj.ProjectID, Action: confirmTask,
		RequestID: "confirm-after-raise", TaskID: paused.TaskID, ExpectedRevision: paused.Revision}, true); err != nil {
		t.Fatal(err)
	}
	store.kickTaskQueue(proj.ProjectID, model)
	store.tasks.wg.Wait()
	resumed, err := lookupTask(ctx, store.db, proj.ProjectID, paused.TaskID)
	if err != nil || resumed.Status != taskSucceeded || calls.Load() != 2 {
		t.Fatalf("unexpected resumed task: %+v, upstream received %d (%v)", resumed, calls.Load(), err)
	}
}

func TestModelRunBudgetV70PreservesStartedUsageAndExcludesQueuedWork(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	legacy, err := sql.Open("sqlite", filepath.Join(dir, workspaceDatabase))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = legacy.Close() })
	if err := migrate(legacy, 70); err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(`INSERT INTO projects (project_id, request_id, title, template_id, status, revision, created_at, max_model_runs)
		VALUES ('legacy', 'create-legacy', 'Budget', 'experiment', 'READY', 1, '2026-01-01T00:00:00.000000000Z', 3);
		INSERT INTO turns (project_id, turn_id, request_id, user_text, created_at, status)
		VALUES ('legacy', 'past-turn', 'past-turn', 'Test', '2026-01-01T00:00:00.000000000Z', 'COMPLETED');
		INSERT INTO workflow_runs (project_id, run_id, workflow_key, status, checkpoints, created_at)
		VALUES ('legacy', 'past-run', 'experiment-v2', 'COMPLETED', 0, '2026-01-01T00:00:00.000000000Z'),
			('legacy', 'queued-run', 'experiment-v2', 'QUEUED', 0, '2026-01-02T00:00:00.000000000Z'),
			('legacy', 'archived-run', 'experiment-v2', 'SUCCEEDED', 0, '2026-01-01T00:00:00.000000000Z');
		INSERT INTO tasks (project_id, task_id, kind, instruction, status, queued_seq, revision, created_at, workflow_run_id, workflow_step)
		VALUES ('legacy', 'past-task', '', 'Test', 'FAILED', 1, 4, '2026-01-01T00:00:00.000000000Z', NULL, NULL),
			('legacy', 'queued-task', '', 'Test', 'QUEUED', 2, 1, '2026-01-02T00:00:00.000000000Z', 'queued-run', 0),
			('legacy', 'cancelled-queued', '', 'Test', 'CANCELLED', 3, 2, '2026-01-01T00:00:00.000000000Z', 'past-run', 1),
			('legacy', 'workflow-step', '', 'Test', 'SUCCEEDED', 4, 3, '2026-01-01T00:00:00.000000000Z', 'past-run', 0),
			('legacy', 'archived-step', '', 'Test', 'SUCCEEDED', NULL, 1, '2026-01-01T00:00:00.000000000Z', 'archived-run', 0),
			('legacy', 'local-task', 'manuscript-check', 'Test', 'SUCCEEDED', 5, 4, '2026-01-01T00:00:00.000000000Z', NULL, NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	model, calls := newBudgetTestModel(t)
	for range 2 {
		store, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		project, err := store.getProject(ctx, "legacy")
		if err != nil || project.ModelRunsUsed != 3 || project.MaxModelRuns != 3 {
			t.Fatalf("unexpected migrated budget: %+v (%v)", project, err)
		}
		if err := store.ResumeQueuedTasks(ctx, model); err != nil {
			t.Fatal(err)
		}
		store.tasks.wg.Wait()
		var runStatus, stepStatus string
		err = store.db.QueryRowContext(ctx, `SELECT w.status, t.status FROM workflow_runs w
			JOIN tasks t ON t.workflow_run_id = w.run_id WHERE w.run_id = 'queued-run'`).Scan(&runStatus, &stepStatus)
		if err != nil || runStatus != workflowPaused || stepStatus != taskInterrupted || calls.Load() != 0 {
			t.Fatalf("expected paused run and interrupted step, got %s/%s, upstream received %d (%v)", runStatus, stepStatus, calls.Load(), err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
