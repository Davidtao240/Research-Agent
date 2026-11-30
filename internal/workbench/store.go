package workbench

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	workspaceDatabase      = "projects.sqlite3"
	workspaceSchemaVersion = 71
	projectColumns         = `project_id, title, display_name, template_id, status, revision, created_at, goal, deliverables, default_turn_mode, max_model_runs, max_output_tokens`
	// Fixed-width UTC timestamps sort chronologically in SQLite.
	createdAtLayout = "2006-01-02T15:04:05.000000000Z"
)

var errRequestConflict = errors.New("request ID is already used for a different project")

// Project is the API representation of a research project.
type Project struct {
	ProjectID       string `json:"projectId"`
	Title           string `json:"title"`
	DisplayName     string `json:"displayName"`
	TemplateID      string `json:"templateId"`
	Status          string `json:"status"`
	Revision        int    `json:"revision"`
	CreatedAt       string `json:"createdAt"`
	Goal            string `json:"goal,omitempty"`
	Deliverables    string `json:"deliverables,omitempty"`
	DefaultTurnMode string `json:"defaultTurnMode"`
	MaxModelRuns    int    `json:"maxModelRuns"`
	MaxOutputTokens int    `json:"maxOutputTokens"`
	ModelRunsUsed   int    `json:"modelRunsUsed"`
}

const (
	projectStartSaveOnly      = "save_only"
	projectStartWorkflow      = "start_workflow"
	projectStartCollaborate   = "collaborate"
)

type createProjectInput struct {
	RequestID       string           `json:"requestId"`
	Title           string           `json:"title"`
	TemplateID      string           `json:"templateId"`
	StartMode       string           `json:"startMode,omitempty"`
	WorkflowOptions *workflowRequest `json:"workflowOptions,omitempty"`
}

type projectCreateLaunchReceipt struct {
	RequestID          string `json:"requestId"`
	StartMode          string `json:"startMode"`
	WorkflowRunID      string `json:"workflowRunId,omitempty"`
	RequestFingerprint string `json:"requestFingerprint,omitempty"`
	LaunchFingerprint  string `json:"launchFingerprint,omitempty"` // Legacy, based on resolved settings.
}

type projectCursor struct {
	createdAt string
	projectID string
}

// Store holds the workspace database and serializes access through one connection.
type Store struct {
	db               *sql.DB
	tasks            taskWorkers
	turns            turnWorkers
	scripts          scriptWorkers
	push             webPushDispatcher
	objectsDir       string
	backupMu         sync.Mutex
	softwarePDFCache softwarePDFCache
	docxPagesMu      sync.Mutex
	latexPDFMu       sync.Mutex
}

// Open creates the data directory if necessary and opens and migrates its database.
func Open(dataDir string) (*Store, error) {
	if dataDir == "" {
		return nil, errors.New("data directory is required")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	filename, err := filepath.Abs(filepath.Join(dataDir, workspaceDatabase))
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	objectsDir := filepath.Join(filepath.Dir(filename), "objects")
	if err := os.MkdirAll(objectsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create object directory: %w", err)
	}
	db, err := sql.Open("sqlite", workspaceSQLiteURI(filename, "_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=journal_mode(WAL)"))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := migrate(db, workspaceSchemaVersion); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	store := &Store{db: db, objectsDir: objectsDir, turns: turnWorkers{active: make(map[string]context.CancelFunc)}}
	if err := store.importLegacyLatexPDFs(context.Background()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("import legacy LaTeX artifacts: %w", err)
	}
	return store, nil
}

func workspaceSQLiteURI(filename, options string) string {
	filename = filepath.ToSlash(filename)
	if !strings.HasPrefix(filename, "/") {
		filename = "/" + filename
	}
	dsn := url.URL{Scheme: "file", Path: filename, RawQuery: options}
	return dsn.String()
}

// Close stops replies and research tasks before releasing the database connection.
func (s *Store) Close() error {
	s.turns.close()
	s.tasks.close()
	s.scripts.close()
	s.closeWebPush()
	return s.db.Close()
}

func migrate(db *sql.DB, target int) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var version int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version < 0 || version > target {
		return fmt.Errorf("unsupported database version %d", version)
	}
	if version == 0 {
		if _, err := tx.Exec(`
			CREATE TABLE projects (
				project_id TEXT NOT NULL PRIMARY KEY,
				request_id TEXT NOT NULL UNIQUE,
				title TEXT NOT NULL,
				template_id TEXT NOT NULL,
				status TEXT NOT NULL,
				revision INTEGER NOT NULL,
				created_at TEXT NOT NULL
			);
			CREATE INDEX projects_created ON projects (created_at DESC, project_id DESC);
			PRAGMA user_version = 1;
		`); err != nil {
			return err
		}
	}
	if version < 2 {
		if _, err := tx.Exec(turnsSchema); err != nil {
			return err
		}
	}
	if version < 3 {
		if _, err := tx.Exec(tasksSchema); err != nil {
			return err
		}
	}
	if version < 4 {
		if _, err := tx.Exec(experimentSchema); err != nil {
			return err
		}
	}
	if version < 5 {
		if _, err := tx.Exec(materialsSchema); err != nil {
			return err
		}
	}
	if version < 6 {
		if _, err := tx.Exec(turnReferenceSchema); err != nil {
			return err
		}
	}
	if version < 7 {
		if _, err := tx.Exec(workspaceSchema); err != nil {
			return err
		}
	}
	if version < 8 {
		if _, err := tx.Exec(wordExportSchema); err != nil {
			return err
		}
	}
	if version < 9 {
		if _, err := tx.Exec(surveySchema); err != nil {
			return err
		}
	}
	if version < 10 {
		if _, err := tx.Exec(literatureSchema); err != nil {
			return err
		}
	}
	if version < 11 {
		if _, err := tx.Exec(workflowSchema); err != nil {
			return err
		}
	}
	if version < 12 {
		if _, err := tx.Exec(projectLifecycleSchema); err != nil {
			return err
		}
	}
	if version < 13 {
		if _, err := tx.Exec(paperOptionsSchema); err != nil {
			return err
		}
	}
	if version < 14 {
		if _, err := tx.Exec(manuscriptReviewSchema); err != nil {
			return err
		}
	}
	if version < 15 {
		if _, err := tx.Exec(selectionEditSchema); err != nil {
			return err
		}
	}
	if version < 16 {
		if _, err := tx.Exec(reviewFindingSchema); err != nil {
			return err
		}
	}
	if version < 17 {
		if _, err := tx.Exec(findingRecheckSchema); err != nil {
			return err
		}
	}
	if version < 18 {
		if _, err := tx.Exec(taskEditSchema); err != nil {
			return err
		}
	}
	if version < 19 {
		if _, err := tx.Exec(workflowRangeSchema); err != nil {
			return err
		}
	}
	if version < 20 {
		if _, err := tx.Exec(workflowRerunSchema); err != nil {
			return err
		}
	}
	if version < 21 {
		if _, err := tx.Exec(workflowAcceptanceSchema); err != nil {
			return err
		}
	}
	if version < 22 {
		if _, err := tx.Exec(workflowSkipSchema); err != nil {
			return err
		}
	}
	if version < 23 {
		if _, err := tx.Exec(workflowTopicSchema); err != nil {
			return err
		}
	}
	if version < 24 {
		if _, err := tx.Exec(taskInputSchema); err != nil {
			return err
		}
	}
	if version < 25 {
		if _, err := tx.Exec(taskTurnSchema); err != nil {
			return err
		}
	}
	if version < 26 {
		if _, err := tx.Exec(turnTaskResultsSchema); err != nil {
			return err
		}
	}
	if version < 27 {
		if _, err := tx.Exec(projectDraftSchema); err != nil {
			return err
		}
	}
	if version < 28 {
		if _, err := tx.Exec(draftMaterialSchema); err != nil {
			return err
		}
	}
	if version < 29 {
		if _, err := tx.Exec(turnProposalSchema); err != nil {
			return err
		}
	}
	if version < 30 {
		if _, err := tx.Exec(projectTurnModeSchema); err != nil {
			return err
		}
	}
	if version < 31 {
		if _, err := tx.Exec(turnWorkflowSchema); err != nil {
			return err
		}
	}
	if version < 32 {
		if _, err := tx.Exec(automaticReviewSchema); err != nil {
			return err
		}
	}
	if version < 33 {
		if _, err := tx.Exec(taskQueueStopSchema); err != nil {
			return err
		}
	}
	if version < 34 {
		if _, err := tx.Exec(taskManuscriptCheckSchema); err != nil {
			return err
		}
	}
	if version < 35 {
		if _, err := tx.Exec(turnManuscriptSelectionSchema); err != nil {
			return err
		}
	}
	if version < 37 {
		if _, err := tx.Exec(turnPolicySchema); err != nil {
			return err
		}
	}
	if version < 38 {
		if _, err := tx.Exec(focusedResearchSchema); err != nil {
			return err
		}
	}
	if version < 39 {
		if _, err := tx.Exec(turnManuscriptSelectionsSchema); err != nil {
			return err
		}
	}
	if version < 40 {
		if _, err := tx.Exec(batchSelectionEditSchema); err != nil {
			return err
		}
	}
	if version < 41 {
		if _, err := tx.Exec(questionnaireSchema); err != nil {
			return err
		}
	}
	if version < 42 {
		if _, err := tx.Exec(engineeringPreviewSchema); err != nil {
			return err
		}
	}
	if version < 43 {
		if _, err := tx.Exec(turnModelReceiptSchema); err != nil {
			return err
		}
	}
	if version < 44 {
		if _, err := tx.Exec(workflowModelSchema); err != nil {
			return err
		}
	}
	if version < 45 {
		if _, err := tx.Exec(taskModelSchema); err != nil {
			return err
		}
	}
	if version < 46 {
		if _, err := tx.Exec(turnModelChoiceSchema); err != nil {
			return err
		}
	}
	if version < 47 {
		if _, err := tx.Exec(workflowStepModelSchema); err != nil {
			return err
		}
	}
	if version < 48 {
		if _, err := tx.Exec(workflowModelRequestSchema); err != nil {
			return err
		}
	}
	if version < 49 {
		if _, err := tx.Exec(notificationsSchema); err != nil {
			return err
		}
	}
	if version < 50 {
		if _, err := tx.Exec(projectTitleSchema); err != nil {
			return err
		}
	}
	if version < 51 && target >= 51 {
		if _, err := tx.Exec(experimentComparisonSchema); err != nil {
			return err
		}
	}
	if version < 52 && target >= 52 {
		if _, err := tx.Exec(imageReviewSchema); err != nil {
			return err
		}
	}
	if version < 53 && target >= 53 {
		if _, err := tx.Exec(imageGenerationSchema); err != nil {
			return err
		}
	}
	if version < 54 && target >= 54 {
		if _, err := tx.Exec(imageGenerationSourcesSchema); err != nil {
			return err
		}
	}
	if version < 55 && target >= 55 {
		if _, err := tx.Exec(manuscriptEvidenceSchema); err != nil {
			return err
		}
	}
	if version < 56 && target >= 56 {
		if _, err := tx.Exec(workflowNotificationsSchema); err != nil {
			return err
		}
	}
	if version < 57 && target >= 57 {
		if _, err := tx.Exec(reviewNotificationsSchema); err != nil {
			return err
		}
	}
	if version < 58 && target >= 58 {
		if _, err := tx.Exec(manuscriptPDFEvidenceSchema); err != nil {
			return err
		}
	}
	if version < 59 && target >= 59 {
		if _, err := tx.Exec(manuscriptPDFCitationSchema); err != nil {
			return err
		}
	}
	if version < 60 && target >= 60 {
		if _, err := tx.Exec(experimentAttemptsSchema); err != nil {
			return err
		}
	}
	if version < 61 && target >= 61 {
		if _, err := tx.Exec(remoteComparisonSchema); err != nil {
			return err
		}
	}
	if version < 62 && target >= 62 {
		if _, err := tx.Exec(remoteComparisonStopSchema); err != nil {
			return err
		}
	}
	if version < 63 && target >= 63 {
		if _, err := tx.Exec(remoteScatterSchema); err != nil {
			return err
		}
	}
	if version < 64 && target >= 64 {
		if _, err := tx.Exec(surveyPlanSchema); err != nil {
			return err
		}
	}
	if version < 65 && target >= 65 {
		if _, err := tx.Exec(scriptRunsSchema); err != nil {
			return err
		}
	}
	if version < 66 && target >= 66 {
		if _, err := tx.Exec(projectTechnicalLimitsSchema); err != nil {
			return err
		}
	}
	if version < 67 && target >= 67 {
		if _, err := tx.Exec(projectEventsSchema); err != nil {
			return err
		}
	}
	if version < 68 && target >= 68 {
		if _, err := tx.Exec(webPushSchema); err != nil {
			return err
		}
	}
	if version < 69 && target >= 69 {
		if _, err := tx.Exec(latexPDFArtifactsSchema); err != nil {
			return err
		}
	}
	if version < 70 && target >= 70 {
		if _, err := tx.Exec(webPushDeliveriesSchema); err != nil {
			return err
		}
	}
	if version < 71 && target >= 71 {
		if err := migrateProjectModelRunBudget(tx); err != nil {
			return err
		}
	}
	if err := recoverDraftPlans(tx); err != nil {
		return err
	}
	if err := recoverInterruptedTurns(tx); err != nil {
		return err
	}
	if err := recoverInterruptedTasks(tx); err != nil {
		return err
	}
	if target >= 60 {
		if err := recoverExperimentAttempts(tx); err != nil {
			return err
		}
	}
	if target >= 65 {
		if err := recoverInterruptedScriptRuns(tx); err != nil {
			return err
		}
	}
	if err := recoverInterruptedWorkflows(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func normalizeProjectStartMode(mode string) string {
	if mode == "" {
		return projectStartSaveOnly
	}
	return mode
}

func projectCreateWorkflowRequest(input createProjectInput, models workflowModels) workflowRequest {
	var req workflowRequest
	if input.WorkflowOptions != nil {
		req = *input.WorkflowOptions
	}
	req.RequestID = input.RequestID
	req.RunID = ""
	req.ExpectedRevision = 0
	req.models = models
	return req
}

// Only request fields participate. Material lookups, model selection and template
// defaults belong to the launch itself and can change before a retry arrives.
func projectCreateRequestFingerprint(req workflowRequest) (string, error) {
	// Empty collections and omitted collections are equivalent for launch.
	if len(req.SkippedSteps) == 0 {
		req.SkippedSteps = nil
	}
	if len(req.StepOrder) == 0 {
		req.StepOrder = nil
	}
	if len(req.EvidenceTaskIDs) == 0 {
		req.EvidenceTaskIDs = nil
	}
	if len(req.StepModelIDs) == 0 {
		req.StepModelIDs = nil
	}
	return projectCreateFingerprint(req)
}

func legacyProjectCreateLaunchFingerprint(startMode, workflowKey string, req workflowRequest, optionsJSON string, target int) (string, error) {
	payload := struct {
		StartMode        string            `json:"startMode"`
		Checkpoints      bool              `json:"checkpoints,omitempty"`
		ThroughStep      string            `json:"throughStep,omitempty"`
		TargetPaperCount int               `json:"targetPaperCount,omitempty"`
		OptionsJSON      string            `json:"optionsJson,omitempty"`
		ModelID          string            `json:"modelId,omitempty"`
		StepModelIDs     map[string]string `json:"stepModelIds,omitempty"`
	}{
		StartMode: startMode,
	}
	if startMode == projectStartWorkflow {
		checkpoints := defaultTemplateCheckpoints(workflowKey)
		if req.Checkpoints != nil {
			checkpoints = *req.Checkpoints
		}
		payload.Checkpoints = checkpoints
		payload.ThroughStep = req.ThroughStep
		payload.TargetPaperCount = target
		payload.OptionsJSON = optionsJSON
		payload.ModelID = req.ModelID
		if len(req.StepModelIDs) > 0 {
			payload.StepModelIDs = req.StepModelIDs
		}
	}
	return projectCreateFingerprint(payload)
}

func projectCreateFingerprint(payload any) (string, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func (receipt projectCreateLaunchReceipt) matchWorkflowRequest(ctx context.Context, tx *sql.Tx, project Project, input createProjectInput) error {
	req := projectCreateWorkflowRequest(input, workflowModels{})
	if receipt.RequestFingerprint != "" {
		fingerprint, err := projectCreateRequestFingerprint(req)
		if err != nil {
			return err
		}
		if fingerprint != receipt.RequestFingerprint {
			return errRequestConflict
		}
		return nil
	}

	// Old receipts stored a fingerprint of the resolved launch options only.
	key := projectWorkflowKey(input.TemplateID)
	options, target, err := workflowStartSettings(ctx, tx, project.ProjectID, key, workflowStart, req)
	if err != nil {
		return err
	}
	fingerprint, err := legacyProjectCreateLaunchFingerprint(receipt.StartMode, key, req, options, target)
	if err != nil {
		return err
	}
	if fingerprint != receipt.LaunchFingerprint {
		return errRequestConflict
	}
	return nil
}

func (s *Store) createProject(ctx context.Context, input createProjectInput) (Project, bool, error) {
	project, _, created, err := s.createProjectWithWorkflow(ctx, input, false, workflowModels{})
	return project, created, err
}

func (s *Store) createProjectWithWorkflow(ctx context.Context, input createProjectInput, modelReady bool, models workflowModels) (Project, *WorkflowRun, bool, error) {
	startMode := normalizeProjectStartMode(input.StartMode)
	defaultMode := turnModeChat
	if startMode == projectStartCollaborate {
		defaultMode = turnModeConfirm
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Project{}, nil, false, err
	}
	defer tx.Rollback()

	project := Project{
		ProjectID: rand.Text(), Title: input.Title, TemplateID: input.TemplateID,
		Status: projectReady, Revision: 1, CreatedAt: time.Now().UTC().Format(createdAtLayout), DefaultTurnMode: defaultMode,
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO projects (project_id, title, created_title, template_id, status, revision, created_at, request_id, default_turn_mode)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (request_id) DO NOTHING
	`, project.ProjectID, project.Title, project.Title, project.TemplateID, project.Status, project.Revision, project.CreatedAt, input.RequestID, project.DefaultTurnMode)
	if err != nil {
		return Project{}, nil, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return Project{}, nil, false, err
	}
	if inserted == 1 {
		var launchedRun *WorkflowRun
		if startMode == projectStartWorkflow {
			wfReq := projectCreateWorkflowRequest(input, models)
			fingerprint, err := projectCreateRequestFingerprint(wfReq)
			if err != nil {
				return Project{}, nil, false, err
			}
			run, _, err := applyWorkflowInTx(ctx, tx, project.ProjectID, workflowStart, wfReq, modelReady)
			if err != nil {
				return Project{}, nil, false, err
			}
			if err := appendProjectEvent(ctx, tx, project.ProjectID, projectEventProjectLaunch, input.RequestID,
				"已创建项目并启动工作流", map[string]any{
					"requestId":          input.RequestID,
					"startMode":          startMode,
					"workflowRunId":      run.RunID,
					"requestFingerprint": fingerprint,
				}); err != nil {
				return Project{}, nil, false, err
			}
			launchedRun = &run
		} else if startMode == projectStartCollaborate {
			if err := appendProjectEvent(ctx, tx, project.ProjectID, projectEventProjectLaunch, input.RequestID,
				"已创建协作项目", map[string]any{
					"requestId": input.RequestID,
					"startMode": startMode,
				}); err != nil {
				return Project{}, nil, false, err
			}
		}
		if err := tx.Commit(); err != nil {
			return Project{}, nil, false, err
		}
		return project, launchedRun, true, nil
	}

	// Compare the original create request even after the research title changes.
	project, err = scanProject(tx.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects
		WHERE request_id = ? AND created_title = ? AND template_id = ?`, input.RequestID, input.Title, input.TemplateID))
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, nil, false, errRequestConflict
	}
	if err != nil {
		return Project{}, nil, false, err
	}
	project.ModelRunsUsed, err = projectModelRunsUsed(ctx, tx, project.ProjectID)
	if err != nil {
		return Project{}, nil, false, err
	}

	var payloadJSON string
	receiptErr := tx.QueryRowContext(ctx, `SELECT payload_json FROM project_events
		WHERE project_id = ? AND kind = ? ORDER BY seq ASC LIMIT 1`,
		project.ProjectID, projectEventProjectLaunch).Scan(&payloadJSON)
	if receiptErr != nil && !errors.Is(receiptErr, sql.ErrNoRows) && !strings.Contains(receiptErr.Error(), "no such table: project_events") {
		return Project{}, nil, false, receiptErr
	}
	if receiptErr == nil {
		var receipt projectCreateLaunchReceipt
		if err := json.Unmarshal([]byte(payloadJSON), &receipt); err != nil {
			return Project{}, nil, false, err
		}
		if receipt.StartMode != startMode {
			return Project{}, nil, false, errRequestConflict
		}
		if startMode == projectStartWorkflow {
			if err := receipt.matchWorkflowRequest(ctx, tx, project, input); err != nil {
				return Project{}, nil, false, err
			}
			run, err := readWorkflow(ctx, tx, project.ProjectID, receipt.WorkflowRunID)
			if err != nil {
				return Project{}, nil, false, err
			}
			return project, &run, false, nil
		}
		return project, nil, false, nil
	}

	// No launch receipt: original create used save_only.
	if startMode != projectStartSaveOnly {
		return Project{}, nil, false, errRequestConflict
	}
	return project, nil, false, nil
}

func (s *Store) getProject(ctx context.Context, id string) (Project, error) {
	project, err := scanProject(s.db.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE project_id = ?`, id))
	if err != nil {
		return Project{}, err
	}
	used, err := projectModelRunsUsed(ctx, s.db, id)
	if err != nil {
		return Project{}, err
	}
	project.ModelRunsUsed = used
	return project, nil
}

func (s *Store) listProjects(ctx context.Context, cursor projectCursor, limit int, status, search string) ([]Project, error) {
	query := `SELECT ` + projectColumns + ` FROM projects WHERE status = ?`
	args := []any{status}
	if search != "" {
		query += ` AND (instr(title, ?) > 0 OR instr(display_name, ?) > 0)`
		args = append(args, search, search)
	}
	if cursor.projectID != "" {
		query += ` AND (created_at, project_id) < (?, ?)`
		args = append(args, cursor.createdAt, cursor.projectID)
	}
	query += ` ORDER BY created_at DESC, project_id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	projects := make([]Project, 0, limit)
	for rows.Next() {
		project, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range projects {
		used, err := projectModelRunsUsed(ctx, s.db, projects[i].ProjectID)
		if err != nil {
			return nil, err
		}
		projects[i].ModelRunsUsed = used
	}
	return projects, nil
}

func scanProject(row interface{ Scan(...any) error }) (Project, error) {
	var project Project
	err := row.Scan(&project.ProjectID, &project.Title, &project.DisplayName, &project.TemplateID, &project.Status,
		&project.Revision, &project.CreatedAt, &project.Goal, &project.Deliverables, &project.DefaultTurnMode,
		&project.MaxModelRuns, &project.MaxOutputTokens)
	return project, err
}
