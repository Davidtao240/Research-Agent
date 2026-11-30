package workbench

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const taskColumns = `ordinal, task_id, instruction, revision, status, created_at, message,
	COALESCE(workflow_run_id, ''), COALESCE(workflow_step, 0), COALESCE(review_version_id, ''), selection_edit, finding_recheck,
	inputs_json, COALESCE(source_turn_id, ''), automatic_review,
	CASE WHEN ` + turnSelectionEdit + ` THEN 'selection-edit' ELSE kind END,
	model_name, reasoning_effort, model_connection`

const standaloneTask = `workflow_run_id IS NULL AND review_version_id IS NULL AND selection_edit = 0 AND finding_recheck = 0 AND automatic_review = 0`
const turnSelectionEdit = `selection_edit = 1 AND source_turn_id IS NOT NULL`
const taskCardFilter = `(` + standaloneTask + ` OR (` + turnSelectionEdit + `))`
const selectionEditTask = "selection-edit"
const tasksWithoutModel = `kind IN ('` + manuscriptCheckTask + `', '` + experimentComparisonTask + `')`

const nextTaskQueuePosition = `(SELECT COALESCE(MAX(queued_seq), 0) + 1 FROM tasks
	WHERE project_id = ? AND status = 'QUEUED')`

const (
	taskProposed    = "PROPOSED"
	taskQueued      = "QUEUED"
	taskRunning     = "RUNNING"
	taskCancelling  = "CANCELLING"
	taskCancelled   = "CANCELLED"
	taskSucceeded   = "SUCCEEDED"
	taskFailed      = "FAILED"
	taskInterrupted = "INTERRUPTED"
)

const (
	proposeTask          = "propose"
	editTask             = "edit"
	confirmTask          = "confirm"
	cancelTask           = "cancel"
	resumeComparisonTask = "resume"
)

var (
	errTaskRevision        = errors.New("task revision changed")
	errTaskState           = errors.New("task cannot be confirmed in its current state")
	errFixedSelectionScope = errors.New("selection edit scope is fixed")
)

// Task is the public record of a proposal and its execution.
type Task struct {
	ordinal         int64
	workflowRunID   string
	workflowStep    int
	reviewVersionID string
	automaticReview bool
	selectionEdit   bool
	findingRecheck  bool
	inputsJSON      string
	model           modelSnapshot
	TaskID          string      `json:"taskId"`
	Instruction     string      `json:"instruction"`
	Revision        int         `json:"revision"`
	Status          string      `json:"status"`
	CreatedAt       string      `json:"createdAt"`
	Message         string      `json:"message,omitempty"`
	Inputs          []taskInput `json:"inputs,omitempty"`
	SourceTurnID    string      `json:"sourceTurnId,omitempty"`
	Kind            string      `json:"kind,omitempty"`
}

type taskRequest struct {
	ProjectID, TaskID, Action, RequestID, Instruction string
	ExpectedRevision                                  int
	InputVersionIDs                                   []string
	SourceTurnID                                      string
	Kind                                              string
	editModel                                         modelSnapshot
}

const tasksSchema = `
	CREATE TABLE tasks (
		ordinal INTEGER PRIMARY KEY,
		project_id TEXT NOT NULL REFERENCES projects(project_id),
		task_id TEXT NOT NULL,
		instruction TEXT NOT NULL,
		revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
		status TEXT NOT NULL CHECK (status IN ('PROPOSED', 'QUEUED', 'RUNNING', 'CANCELLING', 'CANCELLED', 'SUCCEEDED', 'FAILED', 'INTERRUPTED')),
		created_at TEXT NOT NULL,
		queued_seq INTEGER,
		message TEXT NOT NULL DEFAULT '',
		markdown TEXT NOT NULL DEFAULT '',
		UNIQUE (project_id, task_id)
	);
	CREATE INDEX tasks_created ON tasks (project_id, ordinal DESC);
	CREATE INDEX tasks_queue ON tasks (project_id, queued_seq) WHERE status = 'QUEUED';
	CREATE UNIQUE INDEX tasks_active ON tasks (project_id) WHERE status IN ('RUNNING', 'CANCELLING');
	CREATE TABLE task_requests (
		seq INTEGER PRIMARY KEY,
		project_id TEXT NOT NULL,
		task_id TEXT NOT NULL,
		request_id TEXT NOT NULL,
		action TEXT NOT NULL,
		expected_revision INTEGER NOT NULL,
		UNIQUE (project_id, request_id),
		FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, task_id)
	);
	PRAGMA user_version = 3;
`

const taskEditSchema = `
	ALTER TABLE task_requests ADD COLUMN instruction TEXT NOT NULL DEFAULT '';
	UPDATE task_requests SET instruction = (
		SELECT instruction FROM tasks WHERE tasks.project_id = task_requests.project_id AND tasks.task_id = task_requests.task_id
	) WHERE action = 'propose';
	PRAGMA user_version = 18;
`

func recoverInterruptedTasks(tx *sql.Tx) error {
	rows, err := tx.Query(`UPDATE tasks SET revision = revision + 1,
		status = CASE WHEN status = 'CANCELLING' THEN 'CANCELLED' ELSE 'INTERRUPTED' END,
		message = CASE
			WHEN status = 'CANCELLING' THEN ''
			WHEN finding_recheck = 1 THEN '服务重启中断了复查，可重试。'
			WHEN automatic_review = 1 THEN '服务重启中断了审稿，已保存的轮次可以继续。'
			WHEN selection_edit = 1 THEN '服务重启中断了建议生成，可重新提交。'
			WHEN review_version_id IS NOT NULL THEN '服务重启中断了评审，可以按原稿版本重试。'
			WHEN workflow_run_id IS NOT NULL THEN '服务重启中断了此步骤。可以从这里继续。'
			WHEN kind = 'manuscript-check' THEN '服务重启中断了稿件检查，可以重新提出检查。'
			WHEN kind = 'experiment-comparison' THEN '服务重启中断了指标对比。可按原数据继续。'
			WHEN kind = 'image-review' THEN '服务重启中断了图片复查，可以用原图重试。'
			WHEN kind = 'image-generation' THEN '服务重启时未保存生图结果。模型服务可能已经处理该请求。'
			ELSE '服务重启中断了已确认的任务，可以提议一项新任务。'
		END
		WHERE status IN ('RUNNING', 'CANCELLING') OR (status = 'QUEUED' AND kind = '' AND ` + standaloneTask + `)
		RETURNING project_id, task_id, status, kind, COALESCE(workflow_run_id, ''), COALESCE(review_version_id, ''), automatic_review`)
	if err != nil {
		return err
	}
	type interruptedTask struct {
		projectID       string
		taskID          string
		status          string
		kind            string
		workflowRunID   string
		reviewVersionID string
		automaticReview bool
	}
	var recovered []interruptedTask
	for rows.Next() {
		var item interruptedTask
		if err := rows.Scan(&item.projectID, &item.taskID, &item.status, &item.kind, &item.workflowRunID, &item.reviewVersionID, &item.automaticReview); err != nil {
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
		switch {
		case item.reviewVersionID != "":
			if err := appendProjectEvent(context.Background(), tx, item.projectID, projectEventReviewUpdated, item.taskID,
				fmt.Sprintf("服务重启导致模拟评审状态更新为 %s", item.status), map[string]any{
					"reviewId":   item.taskID,
					"reviewType": "manuscript_review",
					"versionId":  item.reviewVersionID,
					"status":     item.status,
					"reason":     "server_restart",
				}); err != nil {
				return err
			}
		case item.automaticReview:
			if err := appendProjectEvent(context.Background(), tx, item.projectID, projectEventReviewUpdated, item.taskID,
				fmt.Sprintf("服务重启导致多轮审稿状态更新为 %s", item.status), map[string]any{
					"reviewId":   item.taskID,
					"reviewType": "automatic_review",
					"status":     item.status,
					"reason":     "server_restart",
				}); err != nil {
				return err
			}
		case item.workflowRunID == "":
			if err := appendProjectEvent(context.Background(), tx, item.projectID, projectEventTaskUpdated, item.taskID,
				fmt.Sprintf("服务重启导致任务状态更新为 %s", item.status), map[string]any{
					"taskId": item.taskID,
					"status": item.status,
					"kind":   item.kind,
					"reason": "server_restart",
				}); err != nil {
				return err
			}
		}
	}
	return nil
}

func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var t Task
	if err := row.Scan(&t.ordinal, &t.TaskID, &t.Instruction, &t.Revision, &t.Status, &t.CreatedAt, &t.Message,
		&t.workflowRunID, &t.workflowStep, &t.reviewVersionID, &t.selectionEdit, &t.findingRecheck,
		&t.inputsJSON, &t.SourceTurnID, &t.automaticReview, &t.Kind,
		&t.model.Model, &t.model.ReasoningEffort, &t.model.connection); err != nil {
		return Task{}, err
	}
	if err := json.Unmarshal([]byte(t.inputsJSON), &t.Inputs); err != nil {
		return Task{}, err
	}
	return t, nil
}

func (s *Store) listTasks(ctx context.Context, projectID, sourceTurnID string, before int64, limit int) ([]Task, error) {
	query := `SELECT ` + taskColumns + ` FROM tasks
		WHERE project_id = ? AND ` + taskCardFilter + ` AND (? = 0 OR ordinal < ?)`
	args := []any{projectID, before, before}
	if sourceTurnID != "" {
		query += ` AND source_turn_id = ?`
		args = append(args, sourceTurnID)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY ordinal DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Task, 0, limit)
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, task)
	}
	return items, rows.Err()
}

// Receipts share the same transaction as the state change. A replay returns
// the current task before checking its revision or model availability.
func (s *Store) applyTaskRequest(ctx context.Context, req taskRequest, modelConfigured bool) (Task, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, false, err
	}
	defer tx.Rollback()

	if len(req.InputVersionIDs) > maxTaskInputs {
		return Task{}, false, errInvalidTaskInput
	}
	var inputIDs string
	if len(req.InputVersionIDs) > 0 || (req.Action == editTask && req.InputVersionIDs != nil) {
		encoded, err := json.Marshal(req.InputVersionIDs)
		if err != nil {
			return Task{}, false, err
		}
		inputIDs = string(encoded)
	}
	var taskID, action, instruction, recordedInputs string
	var revision int
	err = tx.QueryRowContext(ctx, `SELECT task_id, action, expected_revision, instruction, input_version_ids FROM task_requests
		WHERE project_id = ? AND request_id = ?`, req.ProjectID, req.RequestID).Scan(&taskID, &action, &revision, &instruction, &recordedInputs)
	if err == nil {
		if action != req.Action || revision != req.ExpectedRevision || instruction != req.Instruction ||
			recordedInputs != inputIDs || (action != proposeTask && taskID != req.TaskID) {
			return Task{}, false, errRequestConflict
		}
		task, err := lookupTask(ctx, tx, req.ProjectID, taskID)
		if err == nil && action == proposeTask && (task.SourceTurnID != req.SourceTurnID || task.Kind != req.Kind) {
			return Task{}, false, errRequestConflict
		}
		return task, false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Task{}, false, err
	}

	var task Task
	var nextStatus string
	if req.Action == proposeTask {
		if err := checkTaskSource(ctx, tx, req.ProjectID, req.SourceTurnID); err != nil {
			return Task{}, false, err
		}
		inputs, err := resolveTaskInputs(ctx, tx, req.ProjectID, req.Kind, req.InputVersionIDs)
		if err != nil {
			return Task{}, false, err
		}
		task, err = scanTask(tx.QueryRowContext(ctx, `INSERT INTO tasks(project_id, task_id, instruction, status, created_at, inputs_json, source_turn_id, kind)
			SELECT project_id, ?, ?, 'PROPOSED', ?, ?, NULLIF(?, ''), ? FROM projects WHERE project_id = ? RETURNING `+taskColumns,
			rand.Text(), req.Instruction, time.Now().UTC().Format(createdAtLayout), inputs, req.SourceTurnID, req.Kind, req.ProjectID))
		if err != nil {
			return Task{}, false, err
		}
		if err := insertProposalNotification(ctx, tx, req.ProjectID, task.TaskID); err != nil {
			return Task{}, false, err
		}
	} else {
		task, err = lookupTask(ctx, tx, req.ProjectID, req.TaskID)
		if err != nil {
			return Task{}, false, err
		}
		nextStatus, err = nextTaskStatus(task, req, modelConfigured)
		if err != nil {
			return Task{}, false, err
		}
	}

	if nextStatus != "" {
		instruction, inputs, message := task.Instruction, task.inputsJSON, task.Message
		model := task.model
		switch req.Action {
		case editTask:
			instruction = req.Instruction
			if task.Kind == selectionEditTask && (req.InputVersionIDs != nil || len(instruction) > maxEditInstructionBytes) {
				return Task{}, false, errFixedSelectionScope
			}
			if req.InputVersionIDs != nil {
				inputs, err = resolveTaskInputs(ctx, tx, req.ProjectID, task.Kind, req.InputVersionIDs)
				if err != nil {
					return Task{}, false, err
				}
				message = ""
			}
		case resumeComparisonTask:
			message = ""
		case confirmTask:
			if task.Kind != manuscriptCheckTask && task.Kind != experimentComparisonTask {
				if err := checkProjectModelRunBudget(ctx, tx, req.ProjectID); err != nil {
					return Task{}, false, err
				}
			}
			if len(task.Inputs) != 0 {
				var changed bool
				if err := tx.QueryRowContext(ctx, `SELECT `+changedTaskInputs+` FROM tasks WHERE ordinal = ?`, task.ordinal).Scan(&changed); err != nil {
					return Task{}, false, err
				}
				if changed {
					return Task{}, false, errTaskInputChanged
				}
			}
			message = ""
			if task.selectionEdit && model.Model == "" {
				model = req.editModel
			}
		}
		task, err = scanTask(tx.QueryRowContext(ctx, `UPDATE tasks SET status = ?, instruction = ?, inputs_json = ?, message = ?, revision = revision + 1,
			model_name = ?, reasoning_effort = ?, model_connection = ?,
			queued_seq = CASE WHEN ? = 'QUEUED' THEN `+nextTaskQueuePosition+` ELSE queued_seq END
			WHERE project_id = ? AND task_id = ? AND revision = ? RETURNING `+taskColumns,
			nextStatus, instruction, inputs, message, model.Model, model.ReasoningEffort, model.connection,
			nextStatus, req.ProjectID, req.ProjectID, task.TaskID, req.ExpectedRevision))
		if err != nil {
			return Task{}, false, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO task_requests(project_id, task_id, request_id, action, expected_revision, instruction, input_version_ids)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, req.ProjectID, task.TaskID, req.RequestID, req.Action, req.ExpectedRevision, req.Instruction, inputIDs)
	if err != nil {
		return Task{}, false, err
	}
	if req.Action == proposeTask || nextStatus != "" {
		if err := appendProjectEvent(ctx, tx, req.ProjectID, projectEventTaskUpdated, task.TaskID,
			fmt.Sprintf("任务状态更新为 %s", task.Status), map[string]any{
				"taskId":   task.TaskID,
				"status":   task.Status,
				"revision": task.Revision,
				"kind":     task.Kind,
				"action":   req.Action,
			}); err != nil {
			return Task{}, false, err
		}
	}
	return task, true, tx.Commit()
}

func lookupTask(ctx context.Context, db workspaceQuery, projectID, taskID string) (Task, error) {
	return scanTask(db.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks
		WHERE project_id = ? AND task_id = ? AND `+taskCardFilter, projectID, taskID))
}

func nextTaskStatus(task Task, req taskRequest, modelConfigured bool) (string, error) {
	if task.Revision != req.ExpectedRevision {
		return "", errTaskRevision
	}
	if req.Action == editTask {
		if task.Status != taskProposed {
			return "", errTaskState
		}
		return taskProposed, nil
	}
	if req.Action == resumeComparisonTask {
		if task.Kind != experimentComparisonTask || task.Status != taskInterrupted {
			return "", errTaskState
		}
		return taskQueued, nil
	}
	if req.Action == confirmTask {
		if task.Status != taskProposed {
			return "", errTaskState
		}
		if !modelConfigured && task.Kind != manuscriptCheckTask && task.Kind != experimentComparisonTask {
			return "", errModelUnavailable
		}
		return taskQueued, nil
	}
	switch task.Status {
	case taskProposed, taskQueued:
		return taskCancelled, nil
	case taskRunning:
		return taskCancelling, nil
	default:
		return "", nil
	}
}

func (s *Store) claimQueuedTask(ctx context.Context, projectID string, modelConfigured bool) (Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	// An explicit resume receipt for this queued revision authorizes reusing the pinned input.
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = 'PROPOSED', revision = revision + 1, queued_seq = NULL,
		message = CASE WHEN selection_edit = 1 THEN ? ELSE ? END
		WHERE project_id = ? AND status = 'QUEUED' AND `+changedTaskInputs+`
		AND NOT (kind = ? AND EXISTS (
			SELECT 1 FROM task_requests r WHERE r.project_id = tasks.project_id AND r.task_id = tasks.task_id
			AND r.action = ? AND r.expected_revision = tasks.revision - 1
		))`, selectionTaskChangedMessage, taskInputsChangedMessage, projectID, experimentComparisonTask, resumeComparisonTask); err != nil {
		return Task{}, err
	}
	task, err := scanTask(tx.QueryRowContext(ctx, `UPDATE tasks SET status = 'RUNNING', revision = revision + 1
		WHERE project_id = ? AND status = 'QUEUED' AND ordinal = (
			SELECT ordinal FROM tasks WHERE project_id = ? AND status = 'QUEUED' AND (? OR `+tasksWithoutModel+`)
			ORDER BY queued_seq, ordinal LIMIT 1
		) AND NOT EXISTS (SELECT 1 FROM tasks WHERE project_id = ? AND status IN ('RUNNING', 'CANCELLING'))
		RETURNING `+taskColumns, projectID, projectID, modelConfigured, projectID))
	if errors.Is(err, sql.ErrNoRows) {
		if commitErr := tx.Commit(); commitErr != nil {
			return Task{}, commitErr
		}
		return Task{}, err
	}
	if err != nil {
		return Task{}, err
	}
	if task.Kind == experimentComparisonTask {
		if err := recordExperimentClaim(ctx, tx, projectID, task); err != nil {
			return Task{}, err
		}
	}
	if task.workflowRunID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE workflow_runs SET status = 'RUNNING', revision = revision + 1
			WHERE run_id = ?`, task.workflowRunID); err != nil {
			return Task{}, err
		}
	}
	return task, tx.Commit()
}

// The committed cancellation wins against success or failure. A completed
// plan is visible in the same write that marks the task SUCCEEDED.
func (s *Store) finishTask(ctx context.Context, projectID string, task Task, status, message string, result taskResult) error {
	findings := "[]"
	if len(result.findings) != 0 {
		encoded, err := json.Marshal(result.findings)
		if err != nil {
			return err
		}
		findings = string(encoded)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `UPDATE tasks SET revision = revision + 1,
		status = CASE WHEN status = 'CANCELLING' THEN 'CANCELLED' ELSE ? END,
		message = CASE WHEN status = 'RUNNING' THEN ? ELSE '' END,
		markdown = CASE WHEN status = 'RUNNING' AND ? = 'SUCCEEDED' THEN ? ELSE '' END,
		result_json = CASE WHEN status = 'RUNNING' AND ? = 'SUCCEEDED' THEN ? ELSE '' END,
		review_findings = CASE WHEN status = 'RUNNING' AND ? = 'SUCCEEDED' THEN ? ELSE '[]' END,
		workflow_topic_data = CASE WHEN status = 'RUNNING' AND ? = 'SUCCEEDED' THEN ? ELSE '' END
		WHERE project_id = ? AND task_id = ? AND status IN ('RUNNING', 'CANCELLING')
		AND (kind <> ? OR revision = ? + CASE WHEN status = 'CANCELLING' THEN 1 ELSE 0 END)
		RETURNING status`, status, message, status, result.markdown, status, result.jsonArtifact, status, findings,
		status, result.topicData, projectID, task.TaskID, experimentComparisonTask, task.Revision).Scan(&status)
	if err != nil {
		return err
	}
	if task.Kind == experimentComparisonTask {
		if err := finishExperimentAttempt(ctx, tx, projectID, task, status, message, result.jsonArtifact); err != nil {
			return err
		}
	}
	if task.workflowRunID != "" {
		workflowStatus := status
		if status == taskInterrupted && result.modelBudgetBlocked {
			workflowStatus = workflowPaused
		}
		if err := finishWorkflowStep(ctx, tx, projectID, task, workflowStatus); err != nil {
			return err
		}
	}
	if task.automaticReview && status == taskSucceeded {
		if _, err := tx.ExecContext(ctx, `UPDATE automatic_reviews SET stop_reason = ?
			WHERE project_id = ? AND task_id = ?`, result.reviewStopReason, projectID, task.TaskID); err != nil {
			return err
		}
	}
	if task.Kind == imageGenerationTask && status == taskSucceeded {
		material, _, err := insertMaterial(ctx, tx, projectID, result.imageMaterial)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE image_generations SET material_id = ? WHERE project_id = ? AND task_id = ?`,
			material.MaterialID, projectID, task.TaskID); err != nil {
			return err
		}
	}
	switch {
	case task.reviewVersionID != "":
		if err := appendProjectEvent(ctx, tx, projectID, projectEventReviewUpdated, task.TaskID,
			fmt.Sprintf("模拟评审状态更新为 %s", status), map[string]any{
				"reviewId":  task.TaskID,
				"reviewType": "manuscript_review",
				"versionId": task.reviewVersionID,
				"status":    status,
			}); err != nil {
			return err
		}
	case task.automaticReview:
		payload := map[string]any{
			"reviewId":   task.TaskID,
			"reviewType": "automatic_review",
			"status":     status,
		}
		if result.reviewStopReason != "" {
			payload["stopReason"] = result.reviewStopReason
		}
		if err := appendProjectEvent(ctx, tx, projectID, projectEventReviewUpdated, task.TaskID,
			fmt.Sprintf("多轮审稿状态更新为 %s", status), payload); err != nil {
			return err
		}
	case task.workflowRunID == "":
		if err := appendProjectEvent(ctx, tx, projectID, projectEventTaskUpdated, task.TaskID,
			fmt.Sprintf("任务状态更新为 %s", status), map[string]any{
				"taskId": task.TaskID,
				"status": status,
				"kind":   task.Kind,
			}); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.notifyWebPushAfterTaskFinish(ctx, projectID, task, status)
	return nil
}

type taskArtifact struct {
	markdown     string
	jsonArtifact string
	kind         string
	sourceSHA256 string
}

func (s *Store) readTaskArtifact(ctx context.Context, projectID, taskID string) (taskArtifact, error) {
	var artifact taskArtifact
	err := s.db.QueryRowContext(ctx, `SELECT markdown, result_json, kind,
		CASE WHEN `+tasksWithoutModel+` THEN json_extract(inputs_json, '$[0].sha256') ELSE '' END
		FROM tasks WHERE project_id = ? AND task_id = ? AND `+standaloneTask+` AND status = 'SUCCEEDED'`, projectID, taskID).
		Scan(&artifact.markdown, &artifact.jsonArtifact, &artifact.kind, &artifact.sourceSHA256)
	return artifact, err
}
