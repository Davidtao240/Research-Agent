package workbench

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

const workspaceBatchRestoreLimit = 24

var (
	errBatchRestorePathMismatch = errors.New("target version does not belong to the requested path")
	errBatchRollbackScope       = errors.New("rollback scope does not match the original receipt")
	errBatchAlreadyRolledBack   = errors.New("batch restore receipt has already been rolled back")
)

type workspaceRestorePreviewInputItem struct {
	Path            string `json:"path"`
	TargetVersionID string `json:"targetVersionId"`
}

type workspaceRestorePreviewItem struct {
	Path             string `json:"path"`
	CurrentVersionID string `json:"currentVersionId"`
	CurrentSHA256    string `json:"currentSha256"`
	TargetVersionID  string `json:"targetVersionId"`
	TargetSHA256     string `json:"targetSha256"`
	Changed          bool   `json:"changed"`
	Summary          string `json:"summary"`
}

type workspaceRestoreBatchInputItem struct {
	Path                     string `json:"path"`
	TargetVersionID          string `json:"targetVersionId"`
	ExpectedCurrentSHA256    string `json:"expectedCurrentSha256"`
	ExpectedCurrentVersionID string `json:"expectedCurrentVersionId,omitempty"`
}

type workspaceRestoreBatchInput struct {
	RequestID        string                           `json:"requestId,omitempty"`
	TargetTimestamp  string                           `json:"targetTimestamp,omitempty"`
	ExpectedTarget   string                           `json:"expectedTarget,omitempty"`
	ExpectedVersions map[string]string                `json:"expectedVersions,omitempty"`
	RollbackOf       string                           `json:"rollbackOf,omitempty"`
	Items            []workspaceRestoreBatchInputItem `json:"items"`
}

type workspaceRestoreBatchResult struct {
	RequestID       string                           `json:"requestId"`
	RestoreID       string                           `json:"restoreId"`
	TargetTimestamp string                           `json:"targetTimestamp,omitempty"`
	RollbackOf      string                           `json:"rollbackOf,omitempty"`
	Scope           []workspaceRestoreBatchInputItem `json:"scope,omitempty"`
	BeforeSnapshots []WorkspaceFile                  `json:"beforeSnapshots"`
	RestoredFiles   []WorkspaceFile                  `json:"restoredFiles"`
	SkippedFiles    []WorkspaceFile                  `json:"skippedFiles,omitempty"`
	CreatedAt       string                           `json:"createdAt"`
	RolledBack      bool                             `json:"rolledBack"`
}

func (s *Store) registerWorkspaceBatchRestore(mux *http.ServeMux) {
	base := projectsPath + "/{id}/workspace"
	mux.HandleFunc("POST "+base+"/restore-preview", s.handleWorkspaceRestorePreview)
	mux.HandleFunc(base+"/restore-preview", methodNotAllowed("POST"))
	mux.HandleFunc("POST "+base+"/restore-batch", s.handleWorkspaceRestoreBatch)
	mux.HandleFunc(base+"/restore-batch", methodNotAllowed("POST"))

	receiptsBase := projectsPath + "/{id}/files/batch-restore/receipts"
	mux.HandleFunc("GET "+receiptsBase, s.handleListWorkspaceBatchRestoreReceipts)
	mux.HandleFunc(receiptsBase, methodNotAllowed("GET, HEAD"))
	mux.HandleFunc("GET "+receiptsBase+"/{requestId}", s.handleGetWorkspaceBatchRestoreReceipt)
	mux.HandleFunc(receiptsBase+"/{requestId}", methodNotAllowed("GET, HEAD"))
}

func countTextLines(text string) int {
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

func formatRestoreDiffSummary(currentText, targetText string, changed bool) string {
	curLines, tgtLines := countTextLines(currentText), countTextLines(targetText)
	curBytes, tgtBytes := len(currentText), len(targetText)
	if !changed {
		return fmt.Sprintf("内容与当前版本一致（%d 行，%d B），无需变更", curLines, curBytes)
	}
	return fmt.Sprintf("当前 %d 行（%d B）→ 目标 %d 行（%d B），行数 %+d，字节 %+d B",
		curLines, curBytes, tgtLines, tgtBytes, tgtLines-curLines, tgtBytes-curBytes)
}

func normalizeBatchRestoreItems(items []workspaceRestoreBatchInputItem) []workspaceRestoreBatchInputItem {
	normalized := make([]workspaceRestoreBatchInputItem, len(items))
	for i, item := range items {
		normalized[i] = workspaceRestoreBatchInputItem{
			Path:                     item.Path,
			TargetVersionID:          item.TargetVersionID,
			ExpectedCurrentSHA256:    strings.ToLower(strings.TrimSpace(item.ExpectedCurrentSHA256)),
			ExpectedCurrentVersionID: strings.TrimSpace(item.ExpectedCurrentVersionID),
		}
	}
	return normalized
}

func batchRestoreTargetTimestamp(input workspaceRestoreBatchInput) string {
	if targetTS := strings.TrimSpace(input.TargetTimestamp); targetTS != "" {
		return targetTS
	}
	return strings.TrimSpace(input.ExpectedTarget)
}

func rollbackScopeFromReceipt(receipt workspaceRestoreBatchResult) ([]workspaceRestoreBatchInputItem, error) {
	if len(receipt.BeforeSnapshots) == 0 || len(receipt.BeforeSnapshots) > workspaceBatchRestoreLimit ||
		len(receipt.BeforeSnapshots) != len(receipt.RestoredFiles) {
		return nil, errBatchRollbackScope
	}
	restoredByPath := make(map[string]WorkspaceFile, len(receipt.RestoredFiles))
	for _, file := range receipt.RestoredFiles {
		restoredByPath[file.Path] = file
	}
	scope := make([]workspaceRestoreBatchInputItem, 0, len(receipt.BeforeSnapshots))
	for _, before := range receipt.BeforeSnapshots {
		restored, ok := restoredByPath[before.Path]
		if !ok || before.VersionID == "" || restored.VersionID == "" || restored.SHA256 == "" {
			return nil, errBatchRollbackScope
		}
		delete(restoredByPath, before.Path)
		scope = append(scope, workspaceRestoreBatchInputItem{
			Path:                     before.Path,
			TargetVersionID:          before.VersionID,
			ExpectedCurrentSHA256:    restored.SHA256,
			ExpectedCurrentVersionID: restored.VersionID,
		})
	}
	return scope, nil
}

// Older callers send the inverse items explicitly. They may omit the version ID,
// but their paths, targets and digests must match the receipt-derived scope.
func rollbackScopeMatches(requested, derived []workspaceRestoreBatchInputItem) bool {
	if len(requested) != len(derived) {
		return false
	}
	byPath := make(map[string]workspaceRestoreBatchInputItem, len(derived))
	for _, item := range derived {
		byPath[item.Path] = item
	}
	for _, item := range requested {
		want, ok := byPath[item.Path]
		if item.ExpectedCurrentVersionID == "" {
			item.ExpectedCurrentVersionID = want.ExpectedCurrentVersionID
		}
		if !ok || item != want {
			return false
		}
		delete(byPath, item.Path)
	}
	return true
}

func (s *Store) previewWorkspaceBatchRestore(ctx context.Context, projectID string, items []workspaceRestorePreviewInputItem) ([]workspaceRestorePreviewItem, error) {
	if _, err := s.getProject(ctx, projectID); err != nil {
		return nil, err
	}
	results := make([]workspaceRestorePreviewItem, 0, len(items))
	for _, item := range items {
		target, err := s.workspaceVersion(ctx, projectID, item.TargetVersionID)
		if err != nil {
			return nil, err
		}
		if target.Path != item.Path {
			return nil, errBatchRestorePathMismatch
		}
		current, err := s.workspaceFile(ctx, projectID, item.Path)
		if err != nil {
			return nil, err
		}
		currentDoc, err := s.readWorkspaceDocument(current)
		if err != nil {
			return nil, err
		}
		targetDoc, err := s.readWorkspaceDocument(target)
		if err != nil {
			return nil, err
		}
		changed := current.SHA256 != target.SHA256
		results = append(results, workspaceRestorePreviewItem{
			Path:             item.Path,
			CurrentVersionID: current.VersionID,
			CurrentSHA256:    current.SHA256,
			TargetVersionID:  target.VersionID,
			TargetSHA256:     target.SHA256,
			Changed:          changed,
			Summary:          formatRestoreDiffSummary(currentDoc.Content, targetDoc.Content, changed),
		})
	}
	return results, nil
}

func readBatchRestoreReceiptInTx(ctx context.Context, tx *sql.Tx, projectID, id string, allowRestoreID bool) (workspaceRestoreBatchResult, bool, error) {
	var payload string
	err := tx.QueryRowContext(ctx, `SELECT payload_json FROM project_events
		WHERE project_id = ? AND kind = ?
		AND (entity_id = ? OR (? AND json_extract(payload_json, '$.restoreId') = ?))
		ORDER BY (entity_id = ?) DESC, seq ASC LIMIT 1`, projectID, projectEventWorkspaceBatchRestore, id, allowRestoreID, id, id).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return workspaceRestoreBatchResult{}, false, nil
	}
	if err != nil {
		return workspaceRestoreBatchResult{}, false, err
	}
	var receipt workspaceRestoreBatchResult
	if err := json.Unmarshal([]byte(payload), &receipt); err != nil {
		return workspaceRestoreBatchResult{}, false, err
	}
	return receipt, true, nil
}

func (s *Store) listWorkspaceBatchRestoreReceipts(ctx context.Context, projectID string) ([]workspaceRestoreBatchResult, error) {
	if _, err := s.getProject(ctx, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT payload_json FROM project_events
		WHERE project_id = ? AND kind = ?
		ORDER BY seq ASC`, projectID, projectEventWorkspaceBatchRestore)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ordered []workspaceRestoreBatchResult
	rolledBackTargets := make(map[string]bool)
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var receipt workspaceRestoreBatchResult
		if err := json.Unmarshal([]byte(payload), &receipt); err != nil {
			continue
		}
		if receipt.RollbackOf != "" {
			rolledBackTargets[receipt.RollbackOf] = true
		}
		ordered = append(ordered, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Mark receipts that have been rolled back by a later restore receipt, and return newest first.
	result := make([]workspaceRestoreBatchResult, 0, len(ordered))
	for i := len(ordered) - 1; i >= 0; i-- {
		item := ordered[i]
		if rolledBackTargets[item.RequestID] || rolledBackTargets[item.RestoreID] {
			item.RolledBack = true
		}
		result = append(result, item)
	}
	return result, nil
}

func (s *Store) getWorkspaceBatchRestoreReceipt(ctx context.Context, projectID, requestID string) (workspaceRestoreBatchResult, error) {
	receipts, err := s.listWorkspaceBatchRestoreReceipts(ctx, projectID)
	if err != nil {
		return workspaceRestoreBatchResult{}, err
	}
	for _, item := range receipts {
		if item.RequestID == requestID || item.RestoreID == requestID {
			return item, nil
		}
	}
	return workspaceRestoreBatchResult{}, sql.ErrNoRows
}

func (s *Store) executeWorkspaceBatchRestore(ctx context.Context, projectID string, input workspaceRestoreBatchInput) (workspaceRestoreBatchResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return workspaceRestoreBatchResult{}, err
	}
	defer tx.Rollback()

	if _, err := scanProject(tx.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE project_id = ?`, projectID)); err != nil {
		return workspaceRestoreBatchResult{}, err
	}

	normalized := normalizeBatchRestoreItems(input.Items)
	requestID := strings.TrimSpace(input.RequestID)
	rollbackOf := strings.TrimSpace(input.RollbackOf)
	targetTS := batchRestoreTargetTimestamp(input)
	var existing workspaceRestoreBatchResult
	var replay bool
	if requestID != "" {
		existing, replay, err = readBatchRestoreReceiptInTx(ctx, tx, projectID, requestID, false)
		if err != nil {
			return workspaceRestoreBatchResult{}, err
		}
		if replay && (existing.TargetTimestamp != targetTS || (existing.RollbackOf == "") != (rollbackOf == "")) {
			return workspaceRestoreBatchResult{}, errRequestConflict
		}
	} else {
		requestID = rand.Text()
	}

	if rollbackOf == "" {
		if replay {
			if !slices.Equal(existing.Scope, normalized) {
				return workspaceRestoreBatchResult{}, errRequestConflict
			}
			return existing, nil
		}
	} else {
		original, found, err := readBatchRestoreReceiptInTx(ctx, tx, projectID, rollbackOf, true)
		if err != nil {
			return workspaceRestoreBatchResult{}, err
		}
		if !found {
			if replay {
				return workspaceRestoreBatchResult{}, errRequestConflict
			}
			return workspaceRestoreBatchResult{}, sql.ErrNoRows
		}
		derived, err := rollbackScopeFromReceipt(original)
		if err != nil {
			return workspaceRestoreBatchResult{}, err
		}
		matches := len(normalized) == 0 || rollbackScopeMatches(normalized, derived)
		if replay {
			if !matches || (existing.RollbackOf != original.RequestID && existing.RollbackOf != original.RestoreID) ||
				!rollbackScopeMatches(existing.Scope, derived) {
				return workspaceRestoreBatchResult{}, errRequestConflict
			}
			return existing, nil
		}
		if !matches {
			return workspaceRestoreBatchResult{}, errBatchRollbackScope
		}
		var rolledBack bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM project_events WHERE project_id = ? AND kind = ?
			AND json_extract(payload_json, '$.rollbackOf') IN (?, ?)
		)`, projectID, projectEventWorkspaceBatchRestore, original.RequestID, original.RestoreID).Scan(&rolledBack); err != nil {
			return workspaceRestoreBatchResult{}, err
		}
		if original.RolledBack || rolledBack {
			return workspaceRestoreBatchResult{}, errBatchAlreadyRolledBack
		}
		rollbackOf, normalized = original.RequestID, derived
	}
	now := time.Now().UTC().Format(createdAtLayout)
	result := workspaceRestoreBatchResult{
		RequestID:       requestID,
		RestoreID:       rand.Text(),
		TargetTimestamp: targetTS,
		RollbackOf:      rollbackOf,
		Scope:           normalized,
		BeforeSnapshots: make([]WorkspaceFile, 0, len(normalized)),
		RestoredFiles:   make([]WorkspaceFile, 0, len(normalized)),
		SkippedFiles:    make([]WorkspaceFile, 0),
		CreatedAt:       now,
		RolledBack:      false,
	}
	for _, item := range normalized {
		target, err := lookupWorkspaceVersion(ctx, tx, projectID, item.TargetVersionID)
		if err != nil {
			return workspaceRestoreBatchResult{}, err
		}
		if target.Path != item.Path {
			return workspaceRestoreBatchResult{}, errBatchRestorePathMismatch
		}
		targetDoc, err := s.readWorkspaceDocument(target)
		if err != nil {
			return workspaceRestoreBatchResult{}, err
		}
		if err := validateDiagramDocument(target.Path, targetDoc.Content); err != nil {
			return workspaceRestoreBatchResult{}, err
		}
		current, err := currentWorkspaceFile(ctx, tx, projectID, item.Path)
		if err != nil {
			return workspaceRestoreBatchResult{}, err
		}
		if current.SHA256 != item.ExpectedCurrentSHA256 {
			return workspaceRestoreBatchResult{}, errWorkspaceConflict
		}
		if item.ExpectedCurrentVersionID != "" && current.VersionID != item.ExpectedCurrentVersionID {
			return workspaceRestoreBatchResult{}, errWorkspaceConflict
		}
		if expected, ok := input.ExpectedVersions[item.Path]; ok && expected != "" {
			if current.VersionID != expected && current.SHA256 != strings.ToLower(expected) {
				return workspaceRestoreBatchResult{}, errWorkspaceConflict
			}
		}
		result.BeforeSnapshots = append(result.BeforeSnapshots, current)
		if current.SHA256 == target.SHA256 {
			result.RestoredFiles = append(result.RestoredFiles, current)
			result.SkippedFiles = append(result.SkippedFiles, current)
			continue
		}
		restored, err := s.insertWorkspaceVersion(ctx, tx, projectID, target, nil)
		if err != nil {
			return workspaceRestoreBatchResult{}, err
		}
		result.RestoredFiles = append(result.RestoredFiles, restored)
	}

	rawReceipt, err := json.Marshal(result)
	if err != nil {
		return workspaceRestoreBatchResult{}, err
	}
	summary := fmt.Sprintf("批量恢复 %d 个工作区文件", len(result.RestoredFiles))
	if result.RollbackOf != "" {
		summary = fmt.Sprintf("回滚批量恢复 %s（%d 个文件）", result.RollbackOf, len(result.RestoredFiles))
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_events (project_id, kind, entity_id, summary, payload_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		projectID, projectEventWorkspaceBatchRestore, result.RequestID, summary, string(rawReceipt), now); err != nil {
		return workspaceRestoreBatchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return workspaceRestoreBatchResult{}, err
	}
	return result, nil
}

func (s *Store) handleWorkspaceRestorePreview(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Items []workspaceRestorePreviewInputItem `json:"items"`
	}
	if !readJSON(w, r, &input, 64<<10) {
		return
	}
	if len(input.Items) == 0 || len(input.Items) > workspaceBatchRestoreLimit {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请选择 1 至 24 项需要预览恢复的文件版本。")
		return
	}
	seen := make(map[string]bool, len(input.Items))
	for _, item := range input.Items {
		if !validWorkspacePath(item.Path) || !validRequestID(item.TargetVersionID) || seen[item.Path] {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提供有效且不重复的文件路径与目标版本编号。")
			return
		}
		seen[item.Path] = true
	}
	items, err := s.previewWorkspaceBatchRestore(r.Context(), r.PathValue("id"), input.Items)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, struct {
			Items []workspaceRestorePreviewItem `json:"items"`
		}{Items: items})
	case errors.Is(err, errBatchRestorePathMismatch):
		writeError(w, http.StatusUnprocessableEntity, "INVALID_INPUT", "目标版本与指定文件路径不匹配。")
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "该项目、文件或目标版本不存在。")
	default:
		writeStoreError(w, "preview workspace batch restore", err)
	}
}

func (s *Store) handleWorkspaceRestoreBatch(w http.ResponseWriter, r *http.Request) {
	var input workspaceRestoreBatchInput
	if !readJSON(w, r, &input, 64<<10) {
		return
	}
	headerReqID := strings.TrimSpace(r.Header.Get("X-Request-Id"))
	bodyReqID := strings.TrimSpace(input.RequestID)
	if headerReqID != "" && bodyReqID != "" && headerReqID != bodyReqID {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请求头与请求体中的请求编号不一致。")
		return
	}
	if bodyReqID == "" {
		input.RequestID = headerReqID
	}
	if input.RequestID != "" && !validRequestID(input.RequestID) {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提供有效的请求编号。")
		return
	}
	if input.RollbackOf != "" && !validRequestID(input.RollbackOf) {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提供有效的待回滚回执编号。")
		return
	}
	if (input.RollbackOf == "" && len(input.Items) == 0) || len(input.Items) > workspaceBatchRestoreLimit {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请选择 1 至 24 项需要批量恢复的文件版本。")
		return
	}
	seen := make(map[string]bool, len(input.Items))
	for _, item := range input.Items {
		if !validWorkspacePath(item.Path) || !validRequestID(item.TargetVersionID) ||
			item.ExpectedCurrentSHA256 == "" || !validWorkspaceBase(item.ExpectedCurrentSHA256) ||
			(item.ExpectedCurrentVersionID != "" && !validRequestID(item.ExpectedCurrentVersionID)) || seen[item.Path] {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提供有效且不重复的文件路径、目标版本编号及当前文件基线摘要。")
			return
		}
		seen[item.Path] = true
	}
	result, err := s.executeWorkspaceBatchRestore(r.Context(), r.PathValue("id"), input)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, result)
	case errors.Is(err, errRequestConflict):
		writeError(w, http.StatusConflict, "REQUEST_ID_CONFLICT", "该请求编号已用于不同的批量恢复范围。")
	case errors.Is(err, errWorkspaceConflict):
		writeError(w, http.StatusConflict, "VERSION_CONFLICT", "部分文件已有新版本，请重新预览影响后再执行整段恢复。")
	case errors.Is(err, errBatchAlreadyRolledBack):
		writeError(w, http.StatusConflict, "ALREADY_ROLLED_BACK", "该恢复回执已回滚。")
	case errors.Is(err, errBatchRollbackScope):
		writeError(w, http.StatusUnprocessableEntity, "INVALID_INPUT", "回滚范围与原恢复回执不匹配。")
	case errors.Is(err, errBatchRestorePathMismatch):
		writeError(w, http.StatusUnprocessableEntity, "INVALID_INPUT", "目标版本与指定文件路径不匹配。")
	case errors.Is(err, errInvalidDiagram):
		writeError(w, http.StatusUnprocessableEntity, "INVALID_DIAGRAM", "目标流程图版本结构无效，无法恢复。")
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "该项目、文件或目标版本不存在。")
	default:
		writeStoreError(w, "execute workspace batch restore", err)
	}
}

func (s *Store) handleListWorkspaceBatchRestoreReceipts(w http.ResponseWriter, r *http.Request) {
	items, err := s.listWorkspaceBatchRestoreReceipts(r.Context(), r.PathValue("id"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, struct {
			Items []workspaceRestoreBatchResult `json:"items"`
		}{Items: items})
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "项目不存在。")
	default:
		writeStoreError(w, "list workspace batch restore receipts", err)
	}
}

func (s *Store) handleGetWorkspaceBatchRestoreReceipt(w http.ResponseWriter, r *http.Request) {
	requestID := strings.TrimSpace(r.PathValue("requestId"))
	if !validRequestID(requestID) {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提供有效的批量恢复回执编号。")
		return
	}
	item, err := s.getWorkspaceBatchRestoreReceipt(r.Context(), r.PathValue("id"), requestID)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, item)
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "未找到该批量恢复回执。")
	default:
		writeStoreError(w, "get workspace batch restore receipt", err)
	}
}
