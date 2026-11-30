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

func TestWorkflowRerunAndAcceptanceAfterSkippedOptionalStep(t *testing.T) {
	for _, action := range []string{workflowRerun, workflowAccept} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			store, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			project, _, err := store.createProject(ctx, createProjectInput{
				RequestID: "skip-before-plan", Title: "Experiment plan", TemplateID: "experiment",
			})
			if err != nil {
				t.Fatal(err)
			}
			request := workflowRequest{
				RequestID: "start", Checkpoints: new(false),
				StepOrder: []string{"scope", "checklist", "plan"}, SkippedSteps: []string{"checklist"},
			}
			if action == workflowAccept {
				request.ThroughStep = "checklist"
			}
			started, _, err := store.applyWorkflow(ctx, project.ProjectID, workflowStart, request, true)
			if err != nil {
				t.Fatal(err)
			}
			finish := func(step int) {
				t.Helper()
				task, err := store.claimQueuedTask(ctx, project.ProjectID, true)
				if err != nil || task.workflowRunID != started.RunID || task.workflowStep != step {
					t.Fatalf("claim step %d: task=%+v err=%v", step, task, err)
				}
				if err := store.finishTask(ctx, project.ProjectID, task, taskSucceeded, "", taskResult{markdown: "# Result"}); err != nil {
					t.Fatal(err)
				}
			}
			finish(0)
			if action == workflowRerun {
				finish(2)
			}
			current, err := store.latestWorkflow(ctx, project.ProjectID)
			if err != nil || current.Steps[1].Status != workflowStepSkipped {
				t.Fatalf("expected skipped checklist before plan: run=%+v err=%v", current, err)
			}
			if action == workflowRerun {
				if !current.Steps[2].Rerunnable {
					t.Fatal("run should expose plan as eligible for rerun")
				}
				retry, _, err := store.applyWorkflow(ctx, project.ProjectID, action, workflowRequest{
					RequestID: "rerun-plan", RunID: current.RunID, ExpectedRevision: current.Revision, StepKey: "plan",
				}, true)
				if err != nil || retry.Steps[2].Status != taskQueued {
					t.Fatalf("rerun plan after skipped checklist: run=%+v err=%v", retry, err)
				}
				finish(2)
			} else {
				file, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "plan.md", "", "# Saved plan\n")
				if err != nil {
					t.Fatal(err)
				}
				accepted, err := store.acceptWorkflowArtifact(ctx, project.ProjectID, workflowAcceptInput{
					RequestID: "accept-plan", RunID: current.RunID, ExpectedRevision: current.Revision,
					StepKey: "plan", SourceVersionID: file.VersionID,
				})
				if err != nil || accepted.AcceptedArtifactID == "" || accepted.Steps[2].ArtifactID != accepted.AcceptedArtifactID {
					t.Fatalf("accept plan after skipped checklist: result=%+v err=%v", accepted, err)
				}
			}
		})
	}
}

func TestCreateWorkflowReplayAfterMaterialAndModelChange(t *testing.T) {
	ctx := context.Background()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Seed a project-scoped material in the creation transaction so launch can pin it.
	if _, err := store.db.Exec(`CREATE TRIGGER seed_create_material AFTER INSERT ON projects
		WHEN NEW.request_id = 'create-with-material' BEGIN
			INSERT INTO materials (material_id, project_id, name, sha256, size, kind, created_at)
			VALUES ('original-material', NEW.project_id, 'note.md', 'original-hash', 12, 'text', NEW.created_at);
		END`); err != nil {
		t.Fatal(err)
	}
	input := createProjectInput{RequestID: "create-with-material", Title: "Registration", TemplateID: "software_registration",
		StartMode: projectStartWorkflow, WorkflowOptions: &workflowRequest{
			ModelID: alternateWorkflowModelID, Software: &softwareOptions{MaterialIDs: []string{"original-material"}},
		}}
	originalModel, _ := startFixtureModelServer(t, func(int, []byte) (int, string) {
		return http.StatusOK, "# Original model"
	})
	models := workflowModels{options: []modelOption{{ID: alternateWorkflowModelID, modelSnapshot: snapshotModel(originalModel, "original-model", "")}}}
	project, run, created, err := store.createProjectWithWorkflow(ctx, input, true, models)
	if err != nil || !created || run == nil || run.Model != "original-model" {
		t.Fatalf("create: project=%+v run=%+v created=%v err=%v", project, run, created, err)
	}
	if err := store.deleteMaterial(ctx, project.ProjectID, "original-material"); err != nil {
		t.Fatal(err)
	}

	replayed, replayRun, created, err := store.createProjectWithWorkflow(ctx, input, false, workflowModels{})
	if err != nil || created || replayed.ProjectID != project.ProjectID || replayRun == nil || replayRun.RunID != run.RunID ||
		replayRun.Model != "original-model" || !slices.Equal(replayRun.Software.MaterialIDs, []string{"original-material"}) {
		t.Fatalf("replay after removing material and model: project=%+v run=%+v created=%v err=%v", replayed, replayRun, created, err)
	}

	replacement, _ := startFixtureModelServer(t, func(int, []byte) (int, string) {
		return http.StatusOK, "# Replacement model"
	})
	post := func(input createProjectInput) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+projectsPath, strings.NewReader(string(payload)))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		NewHandler(store, nil, HandlerConfig{Model: replacement}).ServeHTTP(response, request)
		return response
	}
	if response := post(input); response.Code != http.StatusOK {
		t.Fatalf("replay with replacement connection: got %d: %s", response.Code, response.Body)
	}
	store.tasks.wg.Wait()
	current, err := store.latestWorkflow(ctx, project.ProjectID)
	if err != nil || current.Status != taskQueued || current.Revision != run.Revision {
		t.Fatalf("replay modified the queued run: run=%+v err=%v", current, err)
	}

	input.WorkflowOptions.Software = &softwareOptions{MaterialIDs: []string{"different-missing-material"}}
	if response := post(input); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "REQUEST_ID_CONFLICT") {
		t.Fatalf("changed material in replay: got %d: %s", response.Code, response.Body)
	}
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM workflow_runs WHERE project_id = ?`, project.ProjectID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("replay created additional runs: count=%d err=%v", count, err)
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

	// A pre-upgrade receipt has only a fingerprint of the normalized launch settings.
	var original createProjectInput
	if err := json.Unmarshal([]byte(createPayload), &original); err != nil {
		t.Fatal(err)
	}
	legacyFingerprint, err := legacyProjectCreateLaunchFingerprint(original.StartMode, completed.WorkflowKey,
		projectCreateWorkflowRequest(original, workflowModels{}), completed.optionsJSON, completed.TargetPaperCount)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE project_events
		SET payload_json = json_set(json_remove(payload_json, '$.requestFingerprint'), '$.launchFingerprint', ?)
		WHERE project_id = ? AND kind = ?`, legacyFingerprint, created.ProjectID, projectEventProjectLaunch); err != nil {
		t.Fatal(err)
	}
	postCreate(NewHandler(store, nil, HandlerConfig{}), createPayload, http.StatusOK)
	postCreate(handler, conflictPayloads[2], http.StatusConflict)

	// 4. Creating with save_only then replaying with start_workflow or collaborate must return 409.
	postCreate(handler, `{"requestId":"save-only-1","title":"仅保存项目","templateId":"experiment","startMode":"save_only"}`, http.StatusCreated)
	for _, mode := range []string{"start_workflow", "collaborate"} {
		body := fmt.Sprintf(`{"requestId":"save-only-1","title":"仅保存项目","templateId":"experiment","startMode":%q}`, mode)
		conflictRes := postCreate(handler, body, http.StatusConflict)
		if !strings.Contains(conflictRes.Body.String(), "REQUEST_ID_CONFLICT") {
			t.Fatalf("save_only -> %s conflict: got %s", mode, conflictRes.Body)
		}
	}

	// Literature review needs verified references in a saved project before launch.
	const reviewPayload = `{"requestId":"review-prerequisite","title":"Review project","templateId":"literature_review","startMode":"start_workflow"}`
	response := postCreate(handler, reviewPayload, http.StatusUnprocessableEntity)
	if !strings.Contains(response.Body.String(), "SOURCE_REQUIRED") {
		t.Fatalf("expected SOURCE_REQUIRED for literature review: %s", response.Body)
	}
	postCreate(handler, strings.Replace(reviewPayload, "start_workflow", "save_only", 1), http.StatusCreated)

	// 5. Missing model rolls back the project atomically (no orphan project).
	noModelHandler := NewHandler(store, nil, HandlerConfig{})
	postCreate(noModelHandler, `{"requestId":"no-model-launch","title":"无模型回滚验证","templateId":"experiment","startMode":"start_workflow"}`, http.StatusServiceUnavailable)
	var orphanCount int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM projects WHERE request_id = 'no-model-launch'`).Scan(&orphanCount); err != nil || orphanCount != 0 {
		t.Fatalf("expected atomic rollback on model unavailable, got orphanCount=%d err=%v", orphanCount, err)
	}
}
