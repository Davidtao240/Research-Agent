package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkspaceBatchRestorePersistedReceiptsAndRestart(t *testing.T) {
	dataDir := t.TempDir()
	store, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Verify DB schema matches current workspaceSchemaVersion without requiring a new table migration.
	var userVersion int
	if err := store.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&userVersion); err != nil {
		t.Fatal(err)
	}
	if userVersion != workspaceSchemaVersion {
		t.Fatalf("expected DB schema v%d, got pragma=%d", workspaceSchemaVersion, userVersion)
	}

	proj, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "b7-proj-1",
		Title:      "批量恢复回执持久化测试",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}
	aV1, err := store.saveWorkspaceDocument(ctx, proj.ProjectID, "paper/a.md", "", "# A v1\n")
	if err != nil {
		t.Fatal(err)
	}
	aV2, err := store.saveWorkspaceDocument(ctx, proj.ProjectID, "paper/a.md", aV1.SHA256, "# A v2\nupdated\n")
	if err != nil {
		t.Fatal(err)
	}
	bV1, err := store.saveWorkspaceDocument(ctx, proj.ProjectID, "paper/b.md", "", "# B v1\n")
	if err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(store, nil, HandlerConfig{})
	doReq := func(h http.Handler, method, path, body, reqIDHeader string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if reqIDHeader != "" {
			req.Header.Set("X-Request-Id", reqIDHeader)
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		return res
	}

	// 1. ExpectedCurrentVersionID conflict must return 409 VERSION_CONFLICT without writing anything.
	conflictPayload, _ := json.Marshal(map[string]any{
		"requestId": "b7-conflict-1",
		"items": []map[string]string{
			{
				"path":                     "paper/a.md",
				"targetVersionId":          aV1.VersionID,
				"expectedCurrentSha256":    aV2.SHA256,
				"expectedCurrentVersionId": aV1.VersionID, // stale versionId
			},
		},
	})
	res := doReq(handler, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/workspace/restore-batch", string(conflictPayload), "")
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "VERSION_CONFLICT") {
		t.Fatalf("expected 409 VERSION_CONFLICT for stale expectedCurrentVersionId, got %d: %s", res.Code, res.Body)
	}

	// 2. Execute batch restore with requestId (a.md changes v2->v1, b.md is already at v1 -> skippedFiles).
	restorePayload, _ := json.Marshal(map[string]any{
		"requestId":       "b7-restore-req-1",
		"targetTimestamp": "2026-11-30T00:00:00Z",
		"items": []map[string]string{
			{
				"path":                     "paper/a.md",
				"targetVersionId":          aV1.VersionID,
				"expectedCurrentSha256":    aV2.SHA256,
				"expectedCurrentVersionId": aV2.VersionID,
			},
			{
				"path":                     "paper/b.md",
				"targetVersionId":          bV1.VersionID,
				"expectedCurrentSha256":    bV1.SHA256,
				"expectedCurrentVersionId": bV1.VersionID,
			},
		},
	})
	res = doReq(handler, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/workspace/restore-batch", string(restorePayload), "")
	if res.Code != http.StatusOK {
		t.Fatalf("batch restore failed: %d %s", res.Code, res.Body)
	}
	var receipt1 workspaceRestoreBatchResult
	if err := json.Unmarshal(res.Body.Bytes(), &receipt1); err != nil {
		t.Fatal(err)
	}
	if receipt1.RequestID != "b7-restore-req-1" || receipt1.RestoreID == "" || receipt1.CreatedAt == "" || receipt1.RolledBack {
		t.Fatalf("unexpected receipt metadata: %+v", receipt1)
	}
	if len(receipt1.BeforeSnapshots) != 2 || len(receipt1.RestoredFiles) != 2 || len(receipt1.SkippedFiles) != 1 {
		t.Fatalf("unexpected receipt file lists: before=%d restored=%d skipped=%d",
			len(receipt1.BeforeSnapshots), len(receipt1.RestoredFiles), len(receipt1.SkippedFiles))
	}

	// Count workspace_versions before replay.
	var versionsBeforeReplay int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_versions WHERE project_id = ?`, proj.ProjectID).Scan(&versionsBeforeReplay); err != nil {
		t.Fatal(err)
	}

	// 3. Idempotent replay with same requestId returns exact receipt without creating duplicate versions.
	res = doReq(handler, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/workspace/restore-batch", string(restorePayload), "")
	if res.Code != http.StatusOK {
		t.Fatalf("idempotent replay failed: %d %s", res.Code, res.Body)
	}
	var replayed workspaceRestoreBatchResult
	if err := json.Unmarshal(res.Body.Bytes(), &replayed); err != nil {
		t.Fatal(err)
	}
	if replayed.RestoreID != receipt1.RestoreID || replayed.RequestID != receipt1.RequestID {
		t.Fatalf("replay returned different receipt: got %+v want %+v", replayed, receipt1)
	}
	var versionsAfterReplay int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_versions WHERE project_id = ?`, proj.ProjectID).Scan(&versionsAfterReplay); err != nil {
		t.Fatal(err)
	}
	if versionsAfterReplay != versionsBeforeReplay {
		t.Fatalf("idempotent replay created duplicate workspace versions: before=%d after=%d", versionsBeforeReplay, versionsAfterReplay)
	}

	// 4. Replaying same requestId with a DIFFERENT scope must return 409 REQUEST_ID_CONFLICT.
	differentScopePayload, _ := json.Marshal(map[string]any{
		"requestId": "b7-restore-req-1",
		"items": []map[string]string{
			{
				"path":                  "paper/a.md",
				"targetVersionId":       aV1.VersionID,
				"expectedCurrentSha256": aV2.SHA256,
			},
		},
	})
	res = doReq(handler, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/workspace/restore-batch", string(differentScopePayload), "")
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "REQUEST_ID_CONFLICT") {
		t.Fatalf("expected 409 REQUEST_ID_CONFLICT for different scope, got %d: %s", res.Code, res.Body)
	}

	// 5. Simulate full server restart: close Store and reopen on the same dataDir!
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	handler2 := NewHandler(reopened, nil, HandlerConfig{})

	// 5a. Replay after restart still returns the persisted receipt without duplicating versions.
	res = doReq(handler2, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/workspace/restore-batch", string(restorePayload), "b7-restore-req-1")
	if res.Code != http.StatusOK {
		t.Fatalf("replay after restart failed: %d %s", res.Code, res.Body)
	}
	var replayedAfterRestart workspaceRestoreBatchResult
	if err := json.Unmarshal(res.Body.Bytes(), &replayedAfterRestart); err != nil {
		t.Fatal(err)
	}
	if replayedAfterRestart.RestoreID != receipt1.RestoreID {
		t.Fatalf("replay after restart returned different restoreId: got %s want %s", replayedAfterRestart.RestoreID, receipt1.RestoreID)
	}

	// 5b. GET /files/batch-restore/receipts and GET .../receipts/{requestId} reload persisted receipt after restart.
	res = doReq(handler2, http.MethodGet, projectsPath+"/"+proj.ProjectID+"/files/batch-restore/receipts", "", "")
	if res.Code != http.StatusOK {
		t.Fatalf("list receipts failed: %d %s", res.Code, res.Body)
	}
	var listRes struct {
		Items []workspaceRestoreBatchResult `json:"items"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &listRes); err != nil {
		t.Fatal(err)
	}
	if len(listRes.Items) != 1 || listRes.Items[0].RequestID != "b7-restore-req-1" || listRes.Items[0].RolledBack {
		t.Fatalf("unexpected persisted receipts list: %+v", listRes.Items)
	}

	res = doReq(handler2, http.MethodGet, projectsPath+"/"+proj.ProjectID+"/files/batch-restore/receipts/b7-restore-req-1", "", "")
	if res.Code != http.StatusOK {
		t.Fatalf("get receipt failed: %d %s", res.Code, res.Body)
	}
	var fetchedReceipt workspaceRestoreBatchResult
	if err := json.Unmarshal(res.Body.Bytes(), &fetchedReceipt); err != nil {
		t.Fatal(err)
	}
	if fetchedReceipt.RestoreID != receipt1.RestoreID || len(fetchedReceipt.BeforeSnapshots) != 2 {
		t.Fatalf("unexpected fetched receipt: %+v", fetchedReceipt)
	}

	// 6. Trigger rollback using server-persisted beforeSnapshots with X-Request-Id header and rollbackOf.
	rollbackPayload, _ := json.Marshal(map[string]any{
		"rollbackOf": fetchedReceipt.RequestID,
		"items": []map[string]string{
			{
				"path":                  fetchedReceipt.BeforeSnapshots[0].Path,
				"targetVersionId":       fetchedReceipt.BeforeSnapshots[0].VersionID,
				"expectedCurrentSha256": fetchedReceipt.RestoredFiles[0].SHA256,
			},
			{
				"path":                  fetchedReceipt.BeforeSnapshots[1].Path,
				"targetVersionId":       fetchedReceipt.BeforeSnapshots[1].VersionID,
				"expectedCurrentSha256": fetchedReceipt.RestoredFiles[1].SHA256,
			},
		},
	})
	res = doReq(handler2, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/workspace/restore-batch", string(rollbackPayload), "b7-rollback-req-1")
	if res.Code != http.StatusOK {
		t.Fatalf("rollback failed: %d %s", res.Code, res.Body)
	}

	firstRollback := append([]byte(nil), res.Body.Bytes()...)
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	handler2 = NewHandler(restarted, nil, HandlerConfig{})

	// A reference-only retry using the restore ID matches the legacy request after restart.
	rollbackByReceipt, _ := json.Marshal(workspaceRestoreBatchInput{RollbackOf: fetchedReceipt.RestoreID})
	res = doReq(handler2, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/workspace/restore-batch", string(rollbackByReceipt), "b7-rollback-req-1")
	if res.Code != http.StatusOK || !bytes.Equal(firstRollback, res.Body.Bytes()) {
		t.Fatalf("expected exact persisted rollback receipt on equivalent retry, got %d: %s", res.Code, res.Body)
	}
	res = doReq(handler2, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/workspace/restore-batch", `{"rollbackOf":"another-receipt"}`, "b7-rollback-req-1")
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "REQUEST_ID_CONFLICT") {
		t.Fatalf("expected rollback request ID to reject a different receipt, got %d: %s", res.Code, res.Body)
	}
	res = doReq(handler2, http.MethodPost, projectsPath+"/"+proj.ProjectID+"/workspace/restore-batch", string(rollbackByReceipt), "b7-rollback-req-2")
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "ALREADY_ROLLED_BACK") {
		t.Fatalf("expected second rollback request to conflict, got %d: %s", res.Code, res.Body)
	}

	// Verify file a.md is back to v2 content!
	curA, err := restarted.workspaceFile(ctx, proj.ProjectID, "paper/a.md")
	if err != nil || curA.SHA256 != aV2.SHA256 {
		t.Fatalf("expected paper/a.md rolled back to v2 sha, got %+v err=%v", curA, err)
	}

	// Verify original receipt is now marked rolledBack=true!
	res = doReq(handler2, http.MethodGet, projectsPath+"/"+proj.ProjectID+"/files/batch-restore/receipts/b7-restore-req-1", "", "")
	if res.Code != http.StatusOK {
		t.Fatalf("get receipt after rollback failed: %d %s", res.Code, res.Body)
	}
	var afterRollback workspaceRestoreBatchResult
	if err := json.Unmarshal(res.Body.Bytes(), &afterRollback); err != nil {
		t.Fatal(err)
	}
	if !afterRollback.RolledBack {
		t.Fatalf("expected original receipt rolledBack=true after rollback, got %+v", afterRollback)
	}

	// Verify project_events persisted both events with kind workspace.batch_restore.
	var eventCount int
	if err := restarted.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_events WHERE project_id = ? AND kind = ?`,
		proj.ProjectID, projectEventWorkspaceBatchRestore).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if eventCount != 2 {
		t.Fatalf("expected 2 persisted workspace.batch_restore events, got %d", eventCount)
	}
}

func TestWorkspaceBatchRollbackValidatesReceiptAndCurrentVersion(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	handler := NewHandler(store, nil, HandlerConfig{})
	createProject := func(id string) string {
		t.Helper()
		project, _, err := store.createProject(ctx, createProjectInput{RequestID: id, Title: id, TemplateID: "paper"})
		if err != nil {
			t.Fatal(err)
		}
		return project.ProjectID
	}
	projectID := createProject("rollback-local")
	otherProjectID := createProject("rollback-foreign")
	const path = "paper/rollback.md"
	save := func(base, content string) WorkspaceDocument {
		t.Helper()
		file, err := store.saveWorkspaceDocument(ctx, projectID, path, base, content)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	v1 := save("", "first")
	v2 := save(v1.SHA256, "second")
	receipt, err := store.executeWorkspaceBatchRestore(ctx, projectID, workspaceRestoreBatchInput{
		RequestID: "restore-local",
		Items:     []workspaceRestoreBatchInputItem{{Path: path, TargetVersionID: v1.VersionID, ExpectedCurrentSHA256: v2.SHA256}},
	})
	if err != nil {
		t.Fatal(err)
	}
	foreignV1, err := store.saveWorkspaceDocument(ctx, otherProjectID, path, "", "first")
	if err != nil {
		t.Fatal(err)
	}
	foreignReceipt, err := store.executeWorkspaceBatchRestore(ctx, otherProjectID, workspaceRestoreBatchInput{
		RequestID: "restore-foreign",
		Items:     []workspaceRestoreBatchInputItem{{Path: path, TargetVersionID: foreignV1.VersionID, ExpectedCurrentSHA256: foreignV1.SHA256}},
	})
	if err != nil {
		t.Fatal(err)
	}
	restored := receipt.RestoredFiles[0]
	legacyItem := workspaceRestoreBatchInputItem{Path: path, TargetVersionID: v2.VersionID, ExpectedCurrentSHA256: restored.SHA256}
	check := func(t *testing.T, input workspaceRestoreBatchInput, status int, code string, wantVersion string) {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+projectsPath+"/"+projectID+"/workspace/restore-batch", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != status || !strings.Contains(res.Body.String(), code) {
			t.Errorf("expected %d %s, got %d: %s", status, code, res.Code, res.Body)
		}
		current, err := store.workspaceFile(ctx, projectID, path)
		if err != nil || current.VersionID != wantVersion {
			t.Errorf("rollback must leave version %s unchanged, got %+v, err=%v", wantVersion, current, err)
		}
	}
	t.Run("unknown receipt", func(t *testing.T) {
		unknownItem := legacyItem
		unknownItem.TargetVersionID = v1.VersionID
		check(t, workspaceRestoreBatchInput{RollbackOf: "unknown", Items: []workspaceRestoreBatchInputItem{unknownItem}}, http.StatusNotFound, "NOT_FOUND", restored.VersionID)
	})
	t.Run("receipt from another project", func(t *testing.T) {
		check(t, workspaceRestoreBatchInput{RollbackOf: foreignReceipt.RestoreID}, http.StatusNotFound, "NOT_FOUND", restored.VersionID)
	})
	t.Run("legacy item disagrees with receipt", func(t *testing.T) {
		forged := legacyItem
		forged.TargetVersionID = v1.VersionID
		check(t, workspaceRestoreBatchInput{RollbackOf: receipt.RequestID, Items: []workspaceRestoreBatchInputItem{forged}}, http.StatusUnprocessableEntity, "INVALID_INPUT", restored.VersionID)
	})
	// Reach the same text through a newer version (an ABA change).
	t.Run("newer version with the same digest", func(t *testing.T) {
		intermediate := save(restored.SHA256, "different edit")
		current := save(intermediate.SHA256, "first")
		if current.SHA256 != restored.SHA256 || current.VersionID == restored.VersionID {
			t.Fatalf("expected identical content with a new version ID, got %+v", current)
		}
		check(t, workspaceRestoreBatchInput{RollbackOf: receipt.RequestID, Items: []workspaceRestoreBatchInputItem{legacyItem}}, http.StatusConflict, "VERSION_CONFLICT", current.VersionID)
	})
}
