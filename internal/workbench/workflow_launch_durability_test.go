package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWorkflowStepOrderHardDependencies(t *testing.T) {
	cases := []struct {
		name      string
		workflow  string
		invalid   []string
		valid     []string
	}{
		{
			name:     "market_research manuscript before analysis",
			workflow: marketResearchWorkflow,
			invalid:  []string{"design", "questionnaire", "manuscript", "analysis"},
			valid:    []string{"design", "questionnaire", "analysis", "manuscript"},
		},
		{
			name:     "math_modeling manuscript before modeling",
			workflow: mathModelingWorkflow,
			invalid:  []string{"analysis", "decomposition", "manuscript", "modeling"},
			valid:    []string{"analysis", "decomposition", "modeling", "manuscript"},
		},
		{
			name:     "big_data_contest manuscript before iteration",
			workflow: bigDataContestWorkflow,
			invalid:  []string{"eda", "baseline", "manuscript", "iteration"},
			valid:    []string{"eda", "baseline", "iteration", "manuscript"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateWorkflowStepOrder(tc.workflow, tc.invalid); !errors.Is(err, errWorkflowStepOrder) {
				t.Fatalf("expected errWorkflowStepOrder for %v, got %v", tc.invalid, err)
			}
			got, err := validateWorkflowStepOrder(tc.workflow, tc.valid)
			if err != nil || !slices.Equal(got, tc.valid) {
				t.Fatalf("expected valid order %v to pass, got %v, err=%v", tc.valid, got, err)
			}
		})
	}
}

func TestWorkflowSkippedLastStepAndRangeTermination(t *testing.T) {
	ctx := context.Background()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	finishStep := func(projectID, runID string, wantStep int, markdown string) {
		t.Helper()
		task, err := store.claimQueuedTask(ctx, projectID, true)
		if err != nil || task.workflowRunID != runID || task.workflowStep != wantStep {
			t.Fatalf("claim step %d of %s: task=%+v err=%v", wantStep, runID, task, err)
		}
		if err := store.finishTask(ctx, projectID, task, taskSucceeded, "", taskResult{markdown: markdown}); err != nil {
			t.Fatal(err)
		}
	}

	// Case A: explicit range ends on a skipped step before the final step (end < len(stages)-1).
	projRange, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "skip-range-end",
		Title:      "跳过区间末步边界验证",
		TemplateID: "experiment",
	})
	if err != nil {
		t.Fatal(err)
	}
	started, applied, err := store.applyWorkflow(ctx, projRange.ProjectID, workflowStart, workflowRequest{
		RequestID:    "start-range-skip",
		Checkpoints:  new(false),
		StepOrder:    []string{"scope", "checklist", "plan"},
		SkippedSteps: []string{"checklist"},
		ThroughStep:  "checklist",
	}, true)
	if err != nil || !applied {
		t.Fatalf("start range-skip workflow: applied=%t err=%v", applied, err)
	}
	finishStep(projRange.ProjectID, started.RunID, 0, "# Scope")

	afterRange, err := store.latestWorkflow(ctx, projRange.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if afterRange.Status != workflowRangeCompleted {
		t.Fatalf("expected RANGE_COMPLETED when skipped step crosses range end, got %s (%+v)", afterRange.Status, afterRange)
	}
	if afterRange.Steps[1].Key != "checklist" || afterRange.Steps[1].Status != workflowStepSkipped {
		t.Fatalf("expected skipped checklist step, got %+v", afterRange.Steps[1])
	}
	if afterRange.Steps[2].Key != "plan" || afterRange.Steps[2].Status != "PENDING" {
		t.Fatalf("expected plan step to remain PENDING past range end, got %+v", afterRange.Steps[2])
	}

	// Continuing should execute the remaining plan step and finish cleanly.
	continued, applied, err := store.applyWorkflow(ctx, projRange.ProjectID, workflowContinue, workflowRequest{
		RequestID:        "continue-range-skip",
		RunID:            afterRange.RunID,
		ExpectedRevision: afterRange.Revision,
	}, true)
	if err != nil || !applied || continued.Status != taskQueued {
		t.Fatalf("continue range-skip workflow: applied=%t status=%s err=%v", applied, continued.Status, err)
	}
	finishStep(projRange.ProjectID, started.RunID, 2, "# Plan")
	doneRange, err := store.latestWorkflow(ctx, projRange.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if doneRange.Status != workflowDone {
		t.Fatalf("expected COMPLETED after continuing plan, got %s", doneRange.Status)
	}

	// Case B: final step of the entire workflow is skipped.
	projFinal, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "skip-final-step",
		Title:      "跳过全流程末步验证",
		TemplateID: "experiment",
	})
	if err != nil {
		t.Fatal(err)
	}
	startedFinal, applied, err := store.applyWorkflow(ctx, projFinal.ProjectID, workflowStart, workflowRequest{
		RequestID:    "start-final-skip",
		Checkpoints:  new(false),
		SkippedSteps: []string{"checklist"},
	}, true)
	if err != nil || !applied {
		t.Fatalf("start final-skip workflow: applied=%t err=%v", applied, err)
	}
	finishStep(projFinal.ProjectID, startedFinal.RunID, 0, "# Scope")
	finishStep(projFinal.ProjectID, startedFinal.RunID, 1, "# Plan")
	doneFinal, err := store.latestWorkflow(ctx, projFinal.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if doneFinal.Status != workflowDone {
		t.Fatalf("expected COMPLETED when final step is skipped, got %s", doneFinal.Status)
	}
	if doneFinal.Steps[2].Key != "checklist" || doneFinal.Steps[2].Status != workflowStepSkipped {
		t.Fatalf("expected final checklist step to be SKIPPED, got %+v", doneFinal.Steps[2])
	}
}

func TestCreateProjectStartWorkflowDurabilityAndIdempotency(t *testing.T) {
	model, _ := startFixtureModelServer(t, func(call int, body []byte) (int, string) {
		return http.StatusOK, "# 阶段产物\n\n## 摘要\n\n测试摘要。\n\n## 结论\n\n测试结论。\n"
	})

	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	handler := NewHandler(store, nil, HandlerConfig{Model: model})
	postCreate := func(h http.Handler, body string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+projectsPath, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != wantStatus {
			t.Fatalf("POST %s: got %d want %d: %s", projectsPath, res.Code, wantStatus, res.Body)
		}
		return res
	}

	// 1. Atomic project create + workflow launch (no second POST /workflow needed).
	createPayload := `{
		"requestId": "durable-launch-1",
		"title": "建项即运行持久化验证",
		"templateId": "full_research",
		"startMode": "start_workflow",
		"workflowOptions": {
			"checkpoints": false,
			"stepOrder": ["literature", "boundary", "contract", "experiment", "manuscript", "check"],
			"skippedSteps": ["check"]
		}
	}`
	res := postCreate(handler, createPayload, http.StatusCreated)
	var created createProjectResponse
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.ProjectID == "" || created.WorkflowRun == nil || created.WorkflowRun.RunID == "" {
		t.Fatalf("expected project and workflowRun in create response, got %+v", created)
	}

	// Wait for the server-launched workflow to complete without any client POST /workflow call.
	deadline := time.Now().Add(10 * time.Second)
	var completed WorkflowRun
	for time.Now().Before(deadline) {
		run, err := store.latestWorkflow(context.Background(), created.ProjectID)
		if err == nil && run.Status == workflowDone {
			completed = run
			break
		}
		if err == nil && (run.Status == taskFailed || run.Status == taskCancelled) {
			t.Fatalf("workflow entered unexpected terminal state: %+v", run)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if completed.Status != workflowDone {
		t.Fatalf("timed out waiting for server-launched workflow to complete")
	}
	if completed.RunID != created.WorkflowRun.RunID {
		t.Fatalf("runId mismatch: got %s want %s", completed.RunID, created.WorkflowRun.RunID)
	}
	if completed.Steps[5].Key != "check" || completed.Steps[5].Status != workflowStepSkipped {
		t.Fatalf("expected skipped check step, got %+v", completed.Steps[5])
	}

	// 2. Replaying the exact same requestId + params returns 200 OK with the same project & workflowRun.
	replayRes := postCreate(handler, createPayload, http.StatusOK)
	var replayed createProjectResponse
	if err := json.Unmarshal(replayRes.Body.Bytes(), &replayed); err != nil {
		t.Fatalf("decode replay response: %v", err)
	}
	if replayed.ProjectID != created.ProjectID || replayed.WorkflowRun == nil || replayed.WorkflowRun.RunID != created.WorkflowRun.RunID {
		t.Fatalf("replay did not return identical project/run: got %+v want project=%s run=%s",
			replayed, created.ProjectID, created.WorkflowRun.RunID)
	}
	var runCount int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM workflow_runs WHERE project_id = ?`, created.ProjectID).Scan(&runCount); err != nil || runCount != 1 {
		t.Fatalf("expected exactly 1 workflow run after replay, got count=%d err=%v", runCount, err)
	}

	// 3. Replaying the same requestId with different launch params must return 409 REQUEST_ID_CONFLICT.
	conflictPayloads := []string{
		`{"requestId":"durable-launch-1","title":"建项即运行持久化验证","templateId":"full_research","startMode":"save_only"}`,
		`{"requestId":"durable-launch-1","title":"建项即运行持久化验证","templateId":"full_research","startMode":"collaborate"}`,
		`{"requestId":"durable-launch-1","title":"建项即运行持久化验证","templateId":"full_research","startMode":"start_workflow","workflowOptions":{"checkpoints":true,"stepOrder":["literature","boundary","contract","experiment","manuscript","check"],"skippedSteps":["check"]}}`,
		`{"requestId":"durable-launch-1","title":"建项即运行持久化验证","templateId":"full_research","startMode":"start_workflow","workflowOptions":{"checkpoints":false,"stepOrder":["boundary","literature","contract","experiment","manuscript","check"],"skippedSteps":["check"]}}`,
		`{"requestId":"durable-launch-1","title":"建项即运行持久化验证","templateId":"full_research","startMode":"start_workflow","workflowOptions":{"checkpoints":false,"stepOrder":["literature","boundary","contract","experiment","manuscript","check"]}}`,
	}
	for i, body := range conflictPayloads {
		conflictRes := postCreate(handler, body, http.StatusConflict)
		if !strings.Contains(conflictRes.Body.String(), "REQUEST_ID_CONFLICT") {
			t.Fatalf("conflict case %d: expected REQUEST_ID_CONFLICT, got %s", i, conflictRes.Body)
		}
	}

	// 4. Creating with save_only then replaying with start_workflow or collaborate must return 409.
	postCreate(handler, `{"requestId":"save-only-1","title":"仅保存项目","templateId":"experiment","startMode":"save_only"}`, http.StatusCreated)
	for _, mode := range []string{"start_workflow", "collaborate"} {
		body := fmt.Sprintf(`{"requestId":"save-only-1","title":"仅保存项目","templateId":"experiment","startMode":%q}`, mode)
		conflictRes := postCreate(handler, body, http.StatusConflict)
		if !strings.Contains(conflictRes.Body.String(), "REQUEST_ID_CONFLICT") {
			t.Fatalf("save_only -> %s conflict: got %s", mode, conflictRes.Body)
		}
	}

	// 5. Missing model rolls back the project atomically (no orphan project).
	noModelHandler := NewHandler(store, nil, HandlerConfig{})
	postCreate(noModelHandler, `{"requestId":"no-model-launch","title":"无模型回滚验证","templateId":"experiment","startMode":"start_workflow"}`, http.StatusServiceUnavailable)
	var orphanCount int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM projects WHERE request_id = 'no-model-launch'`).Scan(&orphanCount); err != nil || orphanCount != 0 {
		t.Fatalf("expected atomic rollback on model unavailable, got orphanCount=%d err=%v", orphanCount, err)
	}
}
