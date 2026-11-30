package workbench

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	workflowStart          = "start"
	workflowContinue       = "continue"
	workflowRerun          = "rerun"
	workflowSkip           = "skip"
	workflowPause          = "pause"
	workflowCancel         = "cancel"
	workflowPausing        = "PAUSING"
	workflowPaused         = "PAUSED"
	workflowDone           = "COMPLETED"
	workflowImported       = "IMPORTED"
	workflowWaiting        = "WAITING_CHECKPOINT"
	workflowRangeCompleted = "RANGE_COMPLETED"
	workflowStepStale      = "STALE"
	workflowThroughLast    = -1
)

var (
	errWorkflowState      = errors.New("workflow action is invalid in the current state")
	errWorkflowRange      = errors.New("invalid workflow range")
	errWorkflowStep       = errors.New("unknown workflow step")
	errWorkflowDependency = errors.New("a preceding workflow step is not complete")
	errReviewSources      = errors.New("literature review needs at least one verified work")
	errReviewTarget       = errors.New("invalid literature source target")
)

const experimentSchema = `
	CREATE TABLE experiment_runs (
		ordinal INTEGER PRIMARY KEY,
		run_id TEXT NOT NULL UNIQUE,
		project_id TEXT NOT NULL REFERENCES projects(project_id),
		revision INTEGER NOT NULL DEFAULT 1,
		status TEXT NOT NULL,
		step_no INTEGER NOT NULL DEFAULT 0,
		checkpoints INTEGER NOT NULL,
		created_at TEXT NOT NULL
	);
	CREATE INDEX experiment_latest ON experiment_runs(project_id, ordinal DESC);
	CREATE TABLE experiment_requests (
		project_id TEXT NOT NULL REFERENCES projects(project_id),
		request_id TEXT NOT NULL,
		run_id TEXT NOT NULL REFERENCES experiment_runs(run_id),
		action TEXT NOT NULL,
		expected_revision INTEGER NOT NULL,
		PRIMARY KEY (project_id, request_id)
	);
	ALTER TABLE tasks ADD COLUMN experiment_run_id TEXT REFERENCES experiment_runs(run_id);
	ALTER TABLE tasks ADD COLUMN experiment_step INTEGER;
	CREATE INDEX experiment_tasks ON tasks(experiment_run_id, experiment_step, ordinal DESC);
	PRAGMA user_version = 4;
`

const workflowSchema = `
	ALTER TABLE experiment_runs RENAME TO workflow_runs;
	ALTER TABLE experiment_requests RENAME TO workflow_requests;
	ALTER TABLE tasks RENAME COLUMN experiment_run_id TO workflow_run_id;
	ALTER TABLE tasks RENAME COLUMN experiment_step TO workflow_step;
	ALTER TABLE workflow_runs ADD COLUMN workflow_key TEXT NOT NULL DEFAULT 'experiment-v1';
	ALTER TABLE workflow_runs ADD COLUMN evidence_json TEXT NOT NULL DEFAULT '[]';
	ALTER TABLE workflow_runs ADD COLUMN target_paper_count INTEGER NOT NULL DEFAULT 0;
	PRAGMA user_version = 11;
`

const workflowRangeSchema = `
	ALTER TABLE workflow_runs ADD COLUMN range_start INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE workflow_runs ADD COLUMN range_end INTEGER NOT NULL DEFAULT -1;
	ALTER TABLE workflow_requests ADD COLUMN through_step TEXT NOT NULL DEFAULT '';
	PRAGMA user_version = 19;
`

const workflowRerunSchema = `
	ALTER TABLE tasks ADD COLUMN workflow_superseded INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE workflow_requests ADD COLUMN step_key TEXT NOT NULL DEFAULT '';
	PRAGMA user_version = 20;
`

type WorkflowScope struct {
	StartStep string `json:"startStep"`
	EndStep   string `json:"endStep"`
}

type WorkflowRun struct {
	RunID               string                 `json:"runId"`
	WorkflowKey         string                 `json:"workflowKey"`
	ProjectTitle        string                 `json:"projectTitle,omitempty"`
	Revision            int                    `json:"revision"`
	Status              string                 `json:"status"`
	Checkpoints         bool                   `json:"checkpoints"`
	ConfirmEachStep     bool                   `json:"confirmEachStep,omitempty"`
	CreatedAt           string                 `json:"createdAt"`
	TargetPaperCount    int                    `json:"targetPaperCount,omitempty"`
	SourceCount         int                    `json:"sourceCount,omitempty"`
	Language            string                 `json:"language,omitempty"`
	Scope               WorkflowScope          `json:"scope"`
	Steps               []WorkflowStep         `json:"steps"`
	AcceptStepKey       string                 `json:"acceptStepKey,omitempty"`
	SkipStepKey         string                 `json:"skipStepKey,omitempty"`
	TopicChoice         *topicChoice           `json:"topicChoice,omitempty"`
	Proposal            *proposalTargets       `json:"proposal,omitempty"`
	Course              *courseSettings        `json:"course,omitempty"`
	Software            *softwareSettings      `json:"software,omitempty"`
	Patent              *patentSettings        `json:"patent,omitempty"`
	Contest             *mathModelingContest   `json:"contest,omitempty"`
	SkippedSteps        []string               `json:"skippedSteps,omitempty"`
	StepOrder           []string               `json:"stepOrder,omitempty"`
	MaxStepRetries      int                    `json:"maxStepRetries,omitempty"`
	EvidenceTasks       []workflowEvidenceTask `json:"evidenceTasks,omitempty"`
	Model               string                 `json:"model,omitempty"`
	ReasoningEffort     string                 `json:"reasoningEffort,omitempty"`
	modelID             string
	modelConnection     string
	stepModels          workflowStepModels
	step                int
	rangeStart          int
	rangeEnd            int
	stepTaskID          string
	templateCheckpoints bool
	selectedTopic       int
	optionsJSON         string
	rangeSourceTurnID   string
}

type WorkflowStep struct {
	Key             string                  `json:"key"`
	Title           string                  `json:"title"`
	Status          string                  `json:"status"`
	Message         string                  `json:"message,omitempty"`
	ArtifactID      string                  `json:"artifactId,omitempty"`
	ArtifactName    string                  `json:"artifactName,omitempty"`
	ArtifactSize    *int64                  `json:"artifactSize,omitempty"`
	ArtifactCount   int                     `json:"artifactCount,omitempty"`
	Rerunnable      bool                    `json:"rerunnable,omitempty"`
	Source          *workflowArtifactSource `json:"source,omitempty"`
	Model           string                  `json:"model,omitempty"`
	ReasoningEffort string                  `json:"reasoningEffort,omitempty"`
}

type workflowRequest struct {
	RequestID        string            `json:"requestId"`
	RunID            string            `json:"runId"`
	ExpectedRevision int               `json:"expectedRevision"`
	Checkpoints      *bool             `json:"checkpoints"`
	ThroughStep      string            `json:"throughStep"`
	StepKey          string            `json:"stepKey"`
	Reason           string            `json:"reason"`
	CandidateNumber  int               `json:"candidateNumber"`
	TargetPaperCount int               `json:"targetPaperCount"`
	Paper            *paperOptions     `json:"paper"`
	Topic            *topicOptions     `json:"topic"`
	Proposal         *proposalOptions  `json:"proposal"`
	Course           *courseOptions    `json:"course"`
	Software         *softwareOptions  `json:"software"`
	Patent           *patentOptions    `json:"patent"`
	ContestID        string            `json:"contestId"`
	SkippedSteps     []string          `json:"skippedSteps"`
	StepOrder        []string          `json:"stepOrder"`
	MaxStepRetries   int               `json:"maxStepRetries"`
	EvidenceTaskIDs  []string          `json:"evidenceTaskIds"`
	ModelID          string            `json:"modelId"`
	StepModelIDs     map[string]string `json:"stepModelIds"`
	sourceTurnID     string
	workflowKey      string
	models           workflowModels
}

func (s *Store) latestWorkflow(ctx context.Context, projectID string) (WorkflowRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkflowRun{}, err
	}
	defer tx.Rollback()
	return readWorkflow(ctx, tx, projectID, "")
}

func workflowRunStatus(status string) string {
	// The first archive importer stored imported runs with the task success status.
	if status == taskSucceeded {
		return workflowImported
	}
	return status
}

func readWorkflow(ctx context.Context, tx *sql.Tx, projectID, runID string) (WorkflowRun, error) {
	var run WorkflowRun
	var skipReason, mode, stepModelsJSON string
	err := tx.QueryRowContext(ctx, `SELECT w.run_id, w.workflow_key, w.revision, w.status, w.checkpoints, w.created_at, w.step_no,
		w.target_paper_count, json_array_length(w.evidence_json), COALESCE(json_extract(w.options_json, '$.language'), ''),
		w.range_start, w.range_end, COALESCE(r.skip_reason, ''), w.selected_topic_number, w.options_json, COALESCE(w.range_source_turn_id, ''),
		COALESCE(t.mode, ''), w.model_id, w.model_name, w.reasoning_effort, w.model_connection, w.step_models_json, w.project_title
		FROM workflow_runs w LEFT JOIN workflow_requests r ON r.project_id = w.project_id AND r.request_id = w.skipped_request_id
		LEFT JOIN turns t ON t.turn_id = w.range_source_turn_id
		WHERE w.project_id = ? AND (? = '' OR w.run_id = ?) ORDER BY w.ordinal DESC LIMIT 1`, projectID, runID, runID).
		Scan(&run.RunID, &run.WorkflowKey, &run.Revision, &run.Status, &run.templateCheckpoints, &run.CreatedAt, &run.step,
			&run.TargetPaperCount, &run.SourceCount, &run.Language, &run.rangeStart, &run.rangeEnd, &skipReason, &run.selectedTopic,
			&run.optionsJSON, &run.rangeSourceTurnID, &mode, &run.modelID, &run.Model, &run.ReasoningEffort, &run.modelConnection, &stepModelsJSON, &run.ProjectTitle)
	if err != nil {
		return WorkflowRun{}, err
	}
	run.Status = workflowRunStatus(run.Status)
	if err := json.Unmarshal([]byte(stepModelsJSON), &run.stepModels); err != nil {
		return WorkflowRun{}, err
	}
	run.ConfirmEachStep = mode == turnModeConfirmAll
	run.Checkpoints = workflowCheckpoints(run.templateCheckpoints, mode)
	switch {
	case run.Status == workflowImported:
		// Archives carry artifacts, without the settings used to execute the run.
	case isProposalWorkflow(run.WorkflowKey):
		run.Proposal = new(proposalTargets)
		if err := json.Unmarshal([]byte(run.optionsJSON), run.Proposal); err != nil {
			return WorkflowRun{}, err
		}
	case isCourseWorkflow(run.WorkflowKey):
		run.Course = new(courseSettings)
		if err := json.Unmarshal([]byte(run.optionsJSON), run.Course); err != nil {
			return WorkflowRun{}, err
		}
	case isSoftwareRegistrationWorkflow(run.WorkflowKey):
		run.Software = new(softwareSettings)
		if err := json.Unmarshal([]byte(run.optionsJSON), run.Software); err != nil {
			return WorkflowRun{}, err
		}
	case isPatentWorkflow(run.WorkflowKey):
		run.Patent = new(patentSettings)
		if err := json.Unmarshal([]byte(run.optionsJSON), run.Patent); err != nil {
			return WorkflowRun{}, err
		}
	}
	runCfg := parseWorkflowRunConfig(run.optionsJSON)
	run.SkippedSteps = runCfg.SkippedSteps
	run.StepOrder = runCfg.StepOrder
	run.MaxStepRetries = runCfg.MaxStepRetries
	run.EvidenceTasks = runCfg.EvidenceTasks
	if run.MaxStepRetries == 0 {
		run.MaxStepRetries = defaultMaxStepRetries
	}
	if run.WorkflowKey == mathModelingWorkflow {
		contestID := runCfg.ContestID
		if contestID == "" {
			contestID = defaultMathModelingContestID
		}
		if contest, ok := mathModelingContestFor(contestID); ok {
			run.Contest = &contest
			if run.Language == "" {
				run.Language = contest.Language
			}
		}
	}
	stages := workflowStagesForRun(run.WorkflowKey, run.optionsJSON)
	last := run.rangeEnd
	if last == workflowThroughLast {
		last = len(stages) - 1
	}
	if run.rangeStart < 0 || last < run.rangeStart || last >= len(stages) {
		return WorkflowRun{}, errors.New("stored workflow range is invalid")
	}
	run.Scope = WorkflowScope{StartStep: stages[run.rangeStart].key, EndStep: stages[last].key}
	run.Steps = make([]WorkflowStep, len(stages))
	for i, stage := range stages {
		model := run.stepModels[stage.key]
		run.Steps[i] = WorkflowStep{Key: stage.key, Title: stage.title, Status: "PENDING", Model: model.Model, ReasoningEffort: model.ReasoningEffort}
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.workflow_step, t.task_id, t.status, t.message, t.workflow_superseded, history.artifacts,
		COALESCE(v.version_id, ''), COALESCE(v.path, ''), COALESCE(v.sha256, ''), t.workflow_topic_data,
		CASE WHEN t.status = 'SUCCEEDED' THEN length(CAST(t.markdown AS BLOB)) ELSE 0 END
		FROM tasks t JOIN (
			SELECT MAX(ordinal) AS latest, COUNT(CASE WHEN status = 'SUCCEEDED' THEN 1 END) AS artifacts
			FROM tasks WHERE workflow_run_id = ? GROUP BY workflow_step
		) history ON t.ordinal = history.latest
		LEFT JOIN workspace_versions v ON v.version_id = t.workflow_source_version_id AND v.project_id = t.project_id`, run.RunID)
	if err != nil {
		return WorkflowRun{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var index, count int
		var size int64
		var superseded bool
		var id, status, message, topicData string
		var source workflowArtifactSource
		if err := rows.Scan(&index, &id, &status, &message, &superseded, &count,
			&source.VersionID, &source.Path, &source.SHA256, &topicData, &size); err != nil {
			return WorkflowRun{}, err
		}
		step := &run.Steps[index]
		step.ArtifactCount = count
		if superseded {
			if count > 0 {
				step.Status = workflowStepStale
			}
			continue
		}
		if index == run.step {
			run.stepTaskID = id
		}
		step.Status, step.Message = status, message
		if status == taskSucceeded {
			step.ArtifactID = id
			step.ArtifactName = workflowArtifactFilename(run.WorkflowKey, stages[index])
			step.ArtifactSize = &size
			if source.VersionID != "" {
				step.Source = &source
			}
			if run.Status != workflowImported && run.WorkflowKey == topicWorkflow && index == topicShortlistStep {
				var choice topicChoice
				if err := json.Unmarshal([]byte(topicData), &choice); err != nil {
					return WorkflowRun{}, err
				}
				choice.SelectedNumber = run.selectedTopic
				run.TopicChoice = &choice
			}
		}
	}
	if skipReason != "" {
		step := &run.Steps[run.step]
		step.Status, step.Message = workflowStepSkipped, skipReason
	}
	for i := range run.Steps {
		if run.Steps[i].Status == "PENDING" && slices.Contains(run.SkippedSteps, run.Steps[i].Key) &&
			(run.Status == workflowDone || i < run.step) {
			run.Steps[i].Status, run.Steps[i].Message = workflowStepSkipped, "启动时已设为跳过"
		}
	}
	for i := range run.Steps {
		run.Steps[i].Rerunnable = workflowRerunEligibility(run, stages, i) == nil
	}
	run.AcceptStepKey = acceptableWorkflowStep(run, stages)
	run.SkipStepKey = skippableWorkflowStep(run, stages)
	return run, rows.Err()
}

func (s *Store) applyWorkflow(ctx context.Context, projectID, action string, req workflowRequest, modelReady bool) (WorkflowRun, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkflowRun{}, false, err
	}
	defer tx.Rollback()
	run, applied, err := applyWorkflowInTx(ctx, tx, projectID, action, req, modelReady)
	if err != nil || !applied {
		return run, false, err
	}
	return run, true, tx.Commit()
}

func applyWorkflowInTx(ctx context.Context, tx *sql.Tx, projectID, action string, req workflowRequest, modelReady bool) (WorkflowRun, bool, error) {
	var template, title string
	if err := tx.QueryRowContext(ctx, `SELECT template_id, title FROM projects WHERE project_id = ?`, projectID).Scan(&template, &title); err != nil {
		return WorkflowRun{}, false, err
	}
	key := projectWorkflowKey(template)
	if key == "" {
		return WorkflowRun{}, false, errWorkflowState
	}
	checkpoints := defaultTemplateCheckpoints(key)
	if req.Checkpoints != nil {
		checkpoints = *req.Checkpoints
	}
	options, target, err := workflowStartSettings(ctx, tx, projectID, key, action, req)
	if err != nil {
		return WorkflowRun{}, false, err
	}
	var runID, recordedAction, recordedEnd, recordedStep, recordedReason string
	var recordedModelID sql.NullString
	var revision, recordedCandidate int
	err = tx.QueryRowContext(ctx, `SELECT run_id, action, expected_revision, through_step, step_key, skip_reason, topic_number, requested_model_id
		FROM workflow_requests WHERE project_id = ? AND request_id = ?`, projectID, req.RequestID).
		Scan(&runID, &recordedAction, &revision, &recordedEnd, &recordedStep, &recordedReason, &recordedCandidate, &recordedModelID)
	if err == nil {
		if recordedAction != action || revision != req.ExpectedRevision || recordedEnd != req.ThroughStep ||
			recordedStep != req.StepKey || recordedReason != req.Reason || recordedCandidate != req.CandidateNumber ||
			(action != workflowStart && runID != req.RunID) {
			return WorkflowRun{}, false, errRequestConflict
		}
		run, err := readWorkflow(ctx, tx, projectID, runID)
		if err == nil && action == workflowStart {
			requested, recorded := req.ModelID, recordedModelID.String
			if !recordedModelID.Valid {
				// Older receipts treated an omitted model as the global default.
				recorded = run.modelID
				if requested == "" {
					requested = defaultModelID
				}
			}
			if checkpoints != run.templateCheckpoints || target != run.TargetPaperCount || requested != recorded ||
				options != run.optionsJSON || !run.stepModels.matches(req.StepModelIDs) {
				return WorkflowRun{}, false, errRequestConflict
			}
		}
		return run, false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return WorkflowRun{}, false, err
	}
	current, err := readWorkflow(ctx, tx, projectID, "")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return WorkflowRun{}, false, err
	}
	prevStatus := current.Status
	if action != workflowStart {
		if current.RunID != req.RunID || current.Revision != req.ExpectedRevision {
			return WorkflowRun{}, false, errTaskRevision
		}
		if current.Status == workflowImported {
			return WorkflowRun{}, false, errWorkflowState
		}
		key = current.WorkflowKey
	}
	if req.workflowKey != "" && req.workflowKey != key {
		return WorkflowRun{}, false, errWorkflowProposalStale
	}
	runOptions := options
	if action != workflowStart {
		runOptions = current.optionsJSON
	}
	stages := workflowStagesForRun(key, runOptions)
	end, err := workflowEndIndex(stages, req.ThroughStep)
	if err != nil {
		return WorkflowRun{}, false, err
	}
	queuesWork := action == workflowStart || action == workflowContinue || action == workflowRerun
	if !queuesWork && req.ThroughStep != "" {
		return WorkflowRun{}, false, errWorkflowRange
	}
	switch action {
	case workflowStart:
		if current.RunID != "" && current.Status != workflowDone && current.Status != taskCancelled && current.Status != workflowImported {
			return WorkflowRun{}, false, errWorkflowState
		}
		current = WorkflowRun{RunID: rand.Text(), WorkflowKey: key, rangeEnd: end}
	case workflowPause:
		if current.Status != taskQueued && current.Status != taskRunning {
			return WorkflowRun{}, false, errWorkflowState
		}
	case workflowCancel:
		switch current.Status {
		case taskQueued, taskRunning, workflowPaused, workflowWaiting, workflowWaitingTopic, workflowRangeCompleted, taskFailed, taskInterrupted:
		default:
			return WorkflowRun{}, false, errWorkflowState
		}
	case workflowRerun:
		step, err := rerunnableStep(current, stages, req.StepKey)
		if err != nil {
			return WorkflowRun{}, false, err
		}
		if key == topicWorkflow && step <= topicShortlistStep {
			current.selectedTopic = 0
		}
		current.step, current.rangeStart, current.rangeEnd = step, step, step
		current.rangeSourceTurnID = ""
	case workflowSelectTopic:
		if current.Status != workflowWaitingTopic || current.TopicChoice == nil {
			return WorkflowRun{}, false, errWorkflowState
		}
		if _, ok := current.TopicChoice.candidate(req.CandidateNumber); !ok {
			return WorkflowRun{}, false, errTopicCandidate
		}
		current.selectedTopic = req.CandidateNumber
		queuesWork = current.rangeEnd != topicShortlistStep
	case workflowSkip:
		if current.SkipStepKey == "" || current.SkipStepKey != req.StepKey {
			return WorkflowRun{}, false, errWorkflowState
		}
	case workflowContinue:
		switch current.Status {
		case workflowRangeCompleted:
			if end != workflowThroughLast && end < current.step {
				return WorkflowRun{}, false, errWorkflowRange
			}
			current.rangeStart, current.rangeEnd = current.step, end
			current.rangeSourceTurnID = req.sourceTurnID
		case workflowWaiting, workflowPaused, taskFailed, taskInterrupted:
			if req.ThroughStep != "" {
				return WorkflowRun{}, false, errWorkflowRange
			}
			if current.Status == taskFailed {
				var failedCount int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks
					WHERE workflow_run_id = ? AND workflow_step = ? AND workflow_superseded = 0 AND status = 'FAILED'`,
					current.RunID, current.step).Scan(&failedCount); err != nil {
					return WorkflowRun{}, false, err
				}
				if failedCount > current.MaxStepRetries {
					return WorkflowRun{}, false, errWorkflowRetryBudget
				}
			}
		default:
			return WorkflowRun{}, false, errWorkflowState
		}
	}
	if queuesWork && !modelReady {
		return WorkflowRun{}, false, errModelUnavailable
	}
	if queuesWork && current.modelConnection != "" && current.modelConnection != req.models.option(defaultModelID).connection {
		return WorkflowRun{}, false, errWorkflowModelConnection
	}
	if queuesWork {
		if err := checkProjectModelRunBudget(ctx, tx, projectID); err != nil {
			return WorkflowRun{}, false, err
		}
	}

	switch action {
	case workflowStart:
		modelID := req.ModelID
		if modelID == "" {
			modelID = req.models.defaultID(template)
		}
		model := req.models.option(modelID)
		if modelID == alternateWorkflowModelID && model.Model == "" {
			return WorkflowRun{}, false, errWorkflowModelUnavailable
		}
		stepModels, err := freezeWorkflowStepModels(workflowStages[key], req.StepModelIDs, req.models.options)
		if err != nil {
			return WorkflowRun{}, false, err
		}
		stepModelsJSON, err := json.Marshal(stepModels)
		if err != nil {
			return WorkflowRun{}, false, err
		}
		evidence := "[]"
		if key == reviewWorkflow || key == paperWorkflow || key == topicWorkflow || isProposalWorkflow(key) ||
			isCourseWorkflow(key) || expandedWorkflowUsesLiterature(key) {
			limit := target
			if limit == 0 {
				limit = defaultReviewTarget
			}
			sources, err := freezeLiteratureSources(ctx, tx, projectID, limit)
			if err != nil {
				return WorkflowRun{}, false, err
			}
			if key == reviewWorkflow && len(sources) == 0 {
				return WorkflowRun{}, false, errReviewSources
			}
			snapshot, err := json.Marshal(sources)
			if err != nil {
				return WorkflowRun{}, false, err
			}
			evidence = string(snapshot)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO workflow_runs
			(run_id, project_id, status, checkpoints, created_at, workflow_key, evidence_json, target_paper_count, options_json,
			 range_end, range_source_turn_id, model_id, model_name, reasoning_effort, model_connection, step_models_json, project_title)
			VALUES (?, ?, 'QUEUED', ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?)`, current.RunID, projectID, checkpoints,
			time.Now().UTC().Format(createdAtLayout), key, evidence, target, options, current.rangeEnd, req.sourceTurnID,
			modelID, model.Model, model.ReasoningEffort, model.connection, string(stepModelsJSON), title); err != nil {
			return WorkflowRun{}, false, err
		}
	case workflowPause, workflowCancel:
		runStatus := taskCancelled
		if action == workflowPause {
			runStatus = workflowPaused
		}
		if current.Status == taskQueued || current.Status == taskRunning {
			stepStatus := taskCancelled
			if current.Status == taskRunning {
				stepStatus, runStatus = taskCancelling, taskCancelling
				if action == workflowPause {
					runStatus = workflowPausing
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = ?, revision = revision + 1
				WHERE project_id = ? AND task_id = ?`, stepStatus, projectID, current.stepTaskID); err != nil {
				return WorkflowRun{}, false, err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE workflow_runs SET status = ?, revision = revision + 1 WHERE run_id = ?`, runStatus, current.RunID)
	case workflowSkip:
		_, err = tx.ExecContext(ctx, `UPDATE workflow_runs SET status = 'COMPLETED', revision = revision + 1,
			range_start = step_no, range_end = step_no, skipped_request_id = ? WHERE run_id = ?`, req.RequestID, current.RunID)
	case workflowRerun:
		// Retain prior attempts for downloads, but remove them from dependency resolution.
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET workflow_superseded = 1
			WHERE workflow_run_id = ? AND workflow_step >= ? AND workflow_superseded = 0`, current.RunID, current.step); err != nil {
			return WorkflowRun{}, false, err
		}
		fallthrough
	case workflowContinue, workflowSelectTopic:
		status := taskQueued
		if !queuesWork {
			status = workflowRangeCompleted
		}
		_, err = tx.ExecContext(ctx, `UPDATE workflow_runs SET status = ?, revision = revision + 1,
			step_no = ?, range_start = ?, range_end = ?, skipped_request_id = NULL, selected_topic_number = ?,
			range_source_turn_id = NULLIF(?, '') WHERE run_id = ?`,
			status, current.step, current.rangeStart, current.rangeEnd, current.selectedTopic, current.rangeSourceTurnID, current.RunID)
	}
	if err != nil {
		return WorkflowRun{}, false, err
	}
	if queuesWork {
		if err := enqueueWorkflowStep(ctx, tx, projectID, current.RunID, current.step, stages[current.step]); err != nil {
			return WorkflowRun{}, false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO workflow_requests
		(project_id, request_id, run_id, action, expected_revision, through_step, step_key, skip_reason, topic_number, requested_model_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, projectID, req.RequestID, current.RunID, action, req.ExpectedRevision,
		req.ThroughStep, req.StepKey, req.Reason, req.CandidateNumber, req.ModelID); err != nil {
		return WorkflowRun{}, false, err
	}
	run, err := readWorkflow(ctx, tx, projectID, current.RunID)
	if err != nil {
		return WorkflowRun{}, false, err
	}
	eventKind := projectEventWorkflowStep
	eventSummary := fmt.Sprintf("工作流执行操作 %s（%s）", action, run.Status)
	eventPayload := map[string]any{
		"runId":       run.RunID,
		"workflowKey": run.WorkflowKey,
		"action":      action,
		"status":      run.Status,
		"revision":    run.Revision,
	}
	if req.StepKey != "" {
		eventPayload["stepKey"] = req.StepKey
	}
	switch action {
	case workflowPause:
		eventKind = projectEventWorkflowCheckpoint
		eventSummary = fmt.Sprintf("工作流已暂停（%s）", run.Status)
	case workflowContinue, workflowSelectTopic:
		if prevStatus == workflowWaiting || prevStatus == workflowWaitingTopic || prevStatus == workflowPaused || prevStatus == workflowRangeCompleted {
			eventKind = projectEventWorkflowCheckpoint
			eventPayload["fromStatus"] = prevStatus
			eventSummary = fmt.Sprintf("已确认工作流检查点继续（%s）", run.Status)
		}
	case workflowRerun:
		eventSummary = fmt.Sprintf("已发起重跑步骤 %s", req.StepKey)
	}
	if err := appendProjectEvent(ctx, tx, projectID, eventKind, run.RunID, eventSummary, eventPayload); err != nil {
		return WorkflowRun{}, false, err
	}
	return run, true, nil
}

func workflowRerunEligibility(run WorkflowRun, stages []workflowStage, index int) error {
	switch run.Status {
	case taskQueued, taskRunning, workflowPausing, taskCancelling, taskCancelled, workflowImported:
		return errWorkflowState
	}
	switch run.Steps[index].Status {
	case taskSucceeded, workflowStepStale, workflowStepSkipped:
	default:
		return errWorkflowState
	}
	if !workflowPrerequisitesMet(run, stages, index) {
		return errWorkflowDependency
	}
	if run.WorkflowKey == topicWorkflow && index == topicContractStep && run.selectedTopic == 0 {
		return errWorkflowState
	}
	return nil
}

func rerunnableStep(run WorkflowRun, stages []workflowStage, key string) (int, error) {
	for i, step := range run.Steps {
		if step.Key == key {
			return i, workflowRerunEligibility(run, stages, i)
		}
	}
	return 0, errWorkflowStep
}

func workflowEndIndex(stages []workflowStage, throughStep string) (int, error) {
	if throughStep == "" {
		return workflowThroughLast, nil
	}
	for i, stage := range stages {
		if stage.key == throughStep {
			return i, nil
		}
	}
	return 0, errWorkflowRange
}

func enqueueWorkflowStep(ctx context.Context, tx *sql.Tx, projectID, runID string, step int, stage workflowStage) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tasks(project_id, task_id, instruction, status, created_at, queued_seq, workflow_run_id, workflow_step)
		VALUES (?, ?, ?, 'QUEUED', ?, `+nextTaskQueuePosition+`, ?, ?)`,
		projectID, rand.Text(), stage.title, time.Now().UTC().Format(createdAtLayout), projectID, runID, step)
	return err
}

func finishWorkflowStep(ctx context.Context, tx *sql.Tx, projectID string, task Task, status string) error {
	stepStatus := status
	// The task records interruption, while the run pauses at the same step.
	pausedByBudget := status == workflowPaused
	if pausedByBudget {
		stepStatus = taskInterrupted
	}
	completedStep := task.workflowStep
	step := task.workflowStep
	var stages []workflowStage
	if status == taskSucceeded {
		var key, mode, optionsJSON string
		var templateCheckpoints bool
		var end int
		if err := tx.QueryRowContext(ctx, `SELECT w.workflow_key, w.checkpoints, w.range_end, COALESCE(t.mode, ''), w.options_json
			FROM workflow_runs w LEFT JOIN turns t ON t.turn_id = w.range_source_turn_id WHERE w.run_id = ?`,
			task.workflowRunID).Scan(&key, &templateCheckpoints, &end, &mode, &optionsJSON); err != nil {
			return err
		}
		runCfg := parseWorkflowRunConfig(optionsJSON)
		checkpoints := workflowCheckpoints(templateCheckpoints, mode)
		stages = workflowStagesForRun(key, optionsJSON)
		if key == topicWorkflow && step == topicShortlistStep && !checkpoints {
			choice, err := readTopicStep[topicChoice](ctx, tx, task.workflowRunID, step)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE workflow_runs SET selected_topic_number = ? WHERE run_id = ?`,
				choice.RecommendedNumber, task.workflowRunID); err != nil {
				return err
			}
		}
		nextStep := step + 1
		for nextStep < len(stages) && slices.Contains(runCfg.SkippedSteps, stages[nextStep].key) {
			nextStep++
		}
		if nextStep >= len(stages) {
			status = workflowDone
			step = len(stages) - 1
		} else {
			switch {
			case checkpoints && key == topicWorkflow && step == topicShortlistStep:
				status = workflowWaitingTopic
			case end >= 0 && nextStep > end:
				status = workflowRangeCompleted
			case mode == turnModeConfirmAll || (checkpoints && stages[step].checkpoint):
				status = workflowWaiting
			default:
				status = taskQueued
			}
			step = nextStep
		}
	}
	if status == taskQueued && stages[step].prompt != "" {
		if err := checkProjectModelRunBudget(ctx, tx, projectID); errors.Is(err, errModelRunBudgetExceeded) {
			status = workflowPaused
			pausedByBudget = true
		} else if err != nil {
			return err
		}
	}
	var finalRunStatus, workflowKey string
	if err := tx.QueryRowContext(ctx, `UPDATE workflow_runs SET
		status = CASE WHEN ? = 'CANCELLED' AND status = 'PAUSING' THEN 'PAUSED' ELSE ? END,
		step_no = ?, revision = revision + 1 WHERE run_id = ? RETURNING status, workflow_key`,
		status, status, step, task.workflowRunID).Scan(&finalRunStatus, &workflowKey); err != nil {
		return err
	}
	if len(stages) == 0 {
		stages = workflowStages[workflowKey]
	}
	completedStepKey := ""
	if completedStep >= 0 && completedStep < len(stages) {
		completedStepKey = stages[completedStep].key
	}
	if err := appendProjectEvent(ctx, tx, projectID, projectEventWorkflowStep, task.workflowRunID,
		fmt.Sprintf("工作流步骤 %s 状态更新为 %s", completedStepKey, stepStatus), map[string]any{
			"runId":          task.workflowRunID,
			"workflowKey":    workflowKey,
			"stepKey":        completedStepKey,
			"stepIndex":      completedStep,
			"status":         stepStatus,
			"workflowStatus": finalRunStatus,
		}); err != nil {
		return err
	}
	if finalRunStatus == workflowWaiting || finalRunStatus == workflowWaitingTopic || finalRunStatus == workflowRangeCompleted || finalRunStatus == workflowPaused {
		nextStepKey := ""
		if step >= 0 && step < len(stages) {
			nextStepKey = stages[step].key
		}
		checkpointPayload := map[string]any{
			"runId":       task.workflowRunID,
			"workflowKey": workflowKey,
			"status":      finalRunStatus,
			"nextStepKey": nextStepKey,
		}
		checkpointSummary := fmt.Sprintf("工作流到达检查点或暂停（%s）", finalRunStatus)
		if pausedByBudget {
			checkpointPayload["reason"] = "MODEL_RUN_BUDGET_EXCEEDED"
			checkpointSummary = "工作流因项目模型运行次数达技术上限而暂停，调高上限后可继续原步骤"
		}
		if err := appendProjectEvent(ctx, tx, projectID, projectEventWorkflowCheckpoint, task.workflowRunID,
			checkpointSummary, checkpointPayload); err != nil {
			return err
		}
	}
	if status == taskQueued {
		return enqueueWorkflowStep(ctx, tx, projectID, task.workflowRunID, step, stages[step])
	}
	return nil
}

func recoverInterruptedWorkflows(tx *sql.Tx) error {
	rows, err := tx.Query(`UPDATE workflow_runs SET revision = revision + 1,
		status = CASE status WHEN 'PAUSING' THEN 'PAUSED' WHEN 'CANCELLING' THEN 'CANCELLED' ELSE 'INTERRUPTED' END
		WHERE status IN ('RUNNING', 'PAUSING', 'CANCELLING')
		RETURNING project_id, run_id, workflow_key, status`)
	if err != nil {
		return err
	}
	type interruptedWorkflow struct {
		projectID   string
		runID       string
		workflowKey string
		status      string
	}
	var recovered []interruptedWorkflow
	for rows.Next() {
		var item interruptedWorkflow
		if err := rows.Scan(&item.projectID, &item.runID, &item.workflowKey, &item.status); err != nil {
			_ = rows.Close()
			return err
		}
		recovered = append(recovered, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range recovered {
		if err := appendProjectEvent(context.Background(), tx, item.projectID, projectEventWorkflowStep, item.runID,
			fmt.Sprintf("服务重启导致工作流状态更新为 %s", item.status), map[string]any{
				"runId":          item.runID,
				"workflowKey":    item.workflowKey,
				"status":         item.status,
				"workflowStatus": item.status,
				"reason":         "server_restart",
			}); err != nil {
			return err
		}
	}
	return nil
}
