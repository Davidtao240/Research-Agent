package workbench

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectEventsSnapshotCursorSSEIsolationAndBackup(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	projectA, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "ev-proj-a",
		Title:      "项目事件流验证 A",
		TemplateID: "experiment",
	})
	if err != nil {
		t.Fatal(err)
	}
	projectB, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "ev-proj-b",
		Title:      "项目事件流隔离 B",
		TemplateID: "freeform",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Trigger file.saved and task.updated events in project A, and file.saved in project B
	doc1, err := store.saveWorkspaceDocument(ctx, projectA.ProjectID, "notes/plan.md", "", "# 初稿\n正文内容\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.saveWorkspaceDocument(ctx, projectB.ProjectID, "other/b.md", "", "隔离内容\n"); err != nil {
		t.Fatal(err)
	}
	proposed, _, err := store.applyTaskRequest(ctx, taskRequest{
		ProjectID:   projectA.ProjectID,
		Action:      proposeTask,
		RequestID:   "ev-task-1",
		Instruction: "整理实验数据",
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.applyTaskRequest(ctx, taskRequest{
		ProjectID:        projectA.ProjectID,
		TaskID:           proposed.TaskID,
		Action:           confirmTask,
		RequestID:        "ev-task-1-confirm",
		ExpectedRevision: proposed.Revision,
	}, true); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.claimQueuedTask(ctx, projectA.ProjectID, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.finishTask(ctx, projectA.ProjectID, claimed, taskSucceeded, "", taskResult{markdown: "# 整理结果\n"}); err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(store, nil, HandlerConfig{})
	eventsURL := func(projectID, query string) string {
		u := "http://127.0.0.1" + projectsPath + "/" + projectID + "/events"
		if query != "" {
			u += "?" + query
		}
		return u
	}

	// 2. JSON snapshot & monotonic sequence verification
	getSnapshot := func(projectID, query, lastEventID string, wantStatus int) ProjectEventsSnapshot {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, eventsURL(projectID, query), nil)
		if lastEventID != "" {
			req.Header.Set("Last-Event-ID", lastEventID)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("GET events (%s, %s) returned %d, want %d: %s", projectID, query, rec.Code, wantStatus, rec.Body)
		}
		var snap ProjectEventsSnapshot
		if wantStatus == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
				t.Fatalf("decode snapshot: %v", err)
			}
		}
		return snap
	}

	getSnapshot("nonexistent-project", "", "", http.StatusNotFound)
	getSnapshot(projectA.ProjectID, "after=-1", "", http.StatusBadRequest)
	getSnapshot(projectA.ProjectID, "limit=201", "", http.StatusBadRequest)

	snap1 := getSnapshot(projectA.ProjectID, "limit=2", "", http.StatusOK)
	if snap1.ProjectID != projectA.ProjectID || snap1.AfterSeq != 0 || len(snap1.Items) != 2 || snap1.LatestSeq != snap1.Items[1].Seq {
		t.Fatalf("unexpected paged snapshot 1: %+v", snap1)
	}
	if snap1.Items[0].Kind != projectEventFileSaved || snap1.Items[0].EntityID != doc1.VersionID {
		t.Fatalf("expected first event file.saved for %s, got %+v", doc1.VersionID, snap1.Items[0])
	}
	if strings.Contains(string(snap1.Items[0].Payload), "正文内容") {
		t.Fatalf("event payload leaked document body: %s", string(snap1.Items[0].Payload))
	}
	snap2 := getSnapshot(projectA.ProjectID, fmt.Sprintf("after=%d&limit=50", snap1.LatestSeq), "", http.StatusOK)
	if len(snap2.Items) != 2 || snap2.Items[0].Seq <= snap1.LatestSeq || snap2.Items[1].Seq <= snap2.Items[0].Seq {
		t.Fatalf("unexpected incremental snapshot 2: %+v", snap2)
	}
	// Verify project B events did not leak into project A
	for _, ev := range append(snap1.Items, snap2.Items...) {
		if strings.Contains(ev.Summary, "other/b.md") {
			t.Fatalf("cross-project event leaked: %+v", ev)
		}
	}

	// Last-Event-ID header cursor continuation with no new events
	emptySnap := getSnapshot(projectA.ProjectID, "", fmt.Sprintf("%d", snap2.LatestSeq), http.StatusOK)
	if len(emptySnap.Items) != 0 || emptySnap.LatestSeq != snap2.LatestSeq || emptySnap.AfterSeq != snap2.LatestSeq {
		t.Fatalf("expected empty incremental snapshot at latestSeq=%d, got %+v", snap2.LatestSeq, emptySnap)
	}

	// 3. SSE streaming mode: sends snapshot + incremental events + live new event, then exits cleanly on cancel
	server := httptest.NewServer(handler)
	defer server.Close()

	sseCtx, sseCancel := context.WithTimeout(ctx, 5*time.Second)
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet,
		server.URL+projectsPath+"/"+projectA.ProjectID+"/events?after="+fmt.Sprintf("%d", snap1.LatestSeq), nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.Header.Set("Accept", "text/event-stream")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.HasPrefix(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE response: %d %s", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}

	// Save a new document concurrently so live SSE picks it up
	doc2Ch := make(chan WorkspaceDocument, 1)
	go func() {
		time.Sleep(150 * time.Millisecond)
		d, saveErr := store.saveWorkspaceDocument(ctx, projectA.ProjectID, doc1.Path, doc1.SHA256, "# 第二版\n更新正文\n")
		if saveErr == nil {
			doc2Ch <- d
		}
	}()

	scanner := bufio.NewScanner(sseResp.Body)
	var sawSnapshot bool
	var snapshotLatestSeq int64
	seenSeqs := make(map[int64]bool)
	var streamedKinds []string
	var lastStreamedSeq int64
	var currentEvent string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			currentEvent = strings.TrimPrefix(line, "event: ")
			continue
		}
		if strings.HasPrefix(line, "data: ") {
			data := strings.TrimPrefix(line, "data: ")
			if currentEvent == "snapshot" {
				sawSnapshot = true
				var snap ProjectEventsSnapshot
				if err := json.Unmarshal([]byte(data), &snap); err != nil || len(snap.Items) != 2 {
					t.Fatalf("invalid SSE snapshot frame: %s (%v)", data, err)
				}
				snapshotLatestSeq = snap.LatestSeq
				for _, item := range snap.Items {
					seenSeqs[item.Seq] = true
				}
			} else {
				var ev ProjectEvent
				if err := json.Unmarshal([]byte(data), &ev); err != nil {
					t.Fatalf("invalid SSE event frame: %s (%v)", data, err)
				}
				if seenSeqs[ev.Seq] {
					t.Fatalf("duplicate SSE event already delivered in snapshot: seq=%d kind=%s", ev.Seq, ev.Kind)
				}
				if ev.Seq <= snapshotLatestSeq || ev.Seq <= lastStreamedSeq {
					t.Fatalf("non-monotonic SSE seq: snapshotLatest=%d prev=%d cur=%d", snapshotLatestSeq, lastStreamedSeq, ev.Seq)
				}
				seenSeqs[ev.Seq] = true
				lastStreamedSeq = ev.Seq
				streamedKinds = append(streamedKinds, ev.Kind)
				if ev.Kind == projectEventFileSaved {
					sseCancel()
					break
				}
			}
			currentEvent = ""
		}
	}
	doc2 := <-doc2Ch
	if !sawSnapshot || len(streamedKinds) != 1 || streamedKinds[0] != projectEventFileSaved {
		t.Fatalf("unexpected SSE stream events (expected 0 snapshot duplicates + 1 live file.saved): sawSnapshot=%v kinds=%v doc2=%s", sawSnapshot, streamedKinds, doc2.VersionID)
	}

	// 4. Backup & restore at v67 preserves project events, and deleting project cleans them up
	var archive bytes.Buffer
	if err := store.writeWorkspaceBackup(ctx, t.TempDir(), &archive); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(t.TempDir(), "v67.zip")
	if err := os.WriteFile(backupPath, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	restoredDir := filepath.Join(t.TempDir(), "restored")
	if err := RestoreWorkspace(ctx, backupPath, restoredDir); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(restoredDir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()

	restoredSnap, err := restored.readProjectEventsSnapshot(ctx, projectA.ProjectID, 0, 50)
	if err != nil || len(restoredSnap.Items) != 5 || restoredSnap.LatestSeq != lastStreamedSeq {
		t.Fatalf("restored v67 lost project events: %+v (%v)", restoredSnap, err)
	}

	if err := restored.deleteProject(ctx, projectA.ProjectID, deleteProjectInput{
		ExpectedRevision: projectA.Revision,
		ConfirmTitle:     projectA.Title,
	}); err != nil {
		t.Fatalf("delete project with events failed: %v", err)
	}
	var remaining int
	if err := restored.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_events WHERE project_id = ?`, projectA.ProjectID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("project_events not cleaned on delete: count=%d err=%v", remaining, err)
	}

	// 5. Verify v66 -> v67 upgrade preserves existing projects and enables project_events
	v66Dir := filepath.Join(t.TempDir(), "v66")
	if err := os.MkdirAll(v66Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyDB, err := sql.Open("sqlite", filepath.Join(v66Dir, workspaceDatabase))
	if err != nil {
		t.Fatal(err)
	}
	legacyDB.SetMaxOpenConns(1)
	if err := migrate(legacyDB, 66); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.ExecContext(ctx, `INSERT INTO projects (project_id, request_id, title, created_title, template_id, status, revision, created_at)
		VALUES ('p-v66', 'req-v66', '旧库课题', '旧库课题', 'freeform', 'READY', 1, '2026-01-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(v66Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if _, err := upgraded.saveWorkspaceDocument(ctx, "p-v66", "draft.md", "", "# 升级后保存\n"); err != nil {
		t.Fatal(err)
	}
	upSnap, err := upgraded.readProjectEventsSnapshot(ctx, "p-v66", 0, 50)
	if err != nil || len(upSnap.Items) != 1 || upSnap.Items[0].Kind != projectEventFileSaved {
		t.Fatalf("upgraded v66->v67 failed to record project events: %+v (%v)", upSnap, err)
	}
}

func TestProjectEventsSSEReconnectAndRestartInterruption(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "ev-reconnect-proj",
		Title:      "断线续读与重启中断事件测试",
		TemplateID: "experiment",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Emit two initial events before first SSE connection.
	doc1, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "notes/a.md", "", "# v1\n")
	if err != nil {
		t.Fatal(err)
	}
	doc2, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "notes/b.md", "", "# v1\n")
	if err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(store, nil, HandlerConfig{})
	server := httptest.NewServer(handler)
	defer server.Close()

	// 1. First SSE connection from cursor 0 receives snapshot (2 items) + 1 live incremental event, zero duplicates.
	readSSEUntil := func(lastEventID string, wantLive int, trigger func()) (ProjectEventsSnapshot, []ProjectEvent) {
		t.Helper()
		sseCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(sseCtx, http.MethodGet,
			server.URL+projectsPath+"/"+project.ProjectID+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/event-stream")
		if lastEventID != "" {
			req.Header.Set("Last-Event-ID", lastEventID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("SSE status %d", resp.StatusCode)
		}
		if trigger != nil {
			go func() {
				time.Sleep(120 * time.Millisecond)
				trigger()
			}()
		}

		scanner := bufio.NewScanner(resp.Body)
		var snap ProjectEventsSnapshot
		var gotSnap bool
		var live []ProjectEvent
		seen := make(map[int64]bool)
		var currentEvent string
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "event: ") {
				currentEvent = strings.TrimPrefix(line, "event: ")
				continue
			}
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			data := strings.TrimPrefix(line, "data: ")
			if currentEvent == "snapshot" {
				if err := json.Unmarshal([]byte(data), &snap); err != nil {
					t.Fatalf("unmarshal snapshot: %v", err)
				}
				gotSnap = true
				for _, item := range snap.Items {
					if seen[item.Seq] {
						t.Fatalf("duplicate seq in snapshot: %d", item.Seq)
					}
					seen[item.Seq] = true
				}
				if wantLive == 0 {
					cancel()
					break
				}
			} else {
				var ev ProjectEvent
				if err := json.Unmarshal([]byte(data), &ev); err != nil {
					t.Fatalf("unmarshal event: %v", err)
				}
				if seen[ev.Seq] {
					t.Fatalf("duplicate seq across snapshot/live SSE: %d", ev.Seq)
				}
				seen[ev.Seq] = true
				live = append(live, ev)
				if len(live) >= wantLive {
					cancel()
					break
				}
			}
			currentEvent = ""
		}
		if !gotSnap {
			t.Fatalf("expected snapshot frame")
		}
		return snap, live
	}

	snap1, live1 := readSSEUntil("", 1, func() {
		_, _ = store.saveWorkspaceDocument(ctx, project.ProjectID, doc1.Path, doc1.SHA256, "# v2\n")
	})
	if len(snap1.Items) != 2 || len(live1) != 1 || live1[0].Seq <= snap1.LatestSeq {
		t.Fatalf("unexpected first SSE pass: snap=%+v live=%+v", snap1, live1)
	}
	disconnectSeq := live1[0].Seq

	// 2. While disconnected, emit another event, then reconnect with Last-Event-ID.
	if _, err := store.saveWorkspaceDocument(ctx, project.ProjectID, doc2.Path, doc2.SHA256, "# v2\n"); err != nil {
		t.Fatal(err)
	}
	snap2, live2 := readSSEUntil(fmt.Sprintf("%d", disconnectSeq), 1, func() {
		_, _ = store.saveWorkspaceDocument(ctx, project.ProjectID, "notes/c.md", "", "# v1\n")
	})
	if len(snap2.Items) != 1 || snap2.Items[0].Seq != disconnectSeq+1 {
		t.Fatalf("Last-Event-ID reconnect expected 1 missed event at seq %d, got %+v", disconnectSeq+1, snap2)
	}
	if len(live2) != 1 || live2[0].Seq != snap2.LatestSeq+1 {
		t.Fatalf("Last-Event-ID reconnect expected 1 live event at seq %d, got %+v", snap2.LatestSeq+1, live2)
	}
	preRestartSeq := live2[0].Seq

	// 3. Seed in-flight turn, task, workflow_run, and script_run, then close & reopen Store (server restart).
	now := time.Now().UTC().Format(createdAtLayout)
	storeClosed := false
	t.Cleanup(func() {
		if !storeClosed {
			_ = store.Close()
		}
	})
	if _, err := store.db.ExecContext(ctx, `INSERT INTO turns (turn_id, project_id, request_id, user_text, answer, status, message, created_at)
		VALUES ('turn-inflight', ?, 'req-turn-inflight', 'hi', '', 'RUNNING', '', ?)`, project.ProjectID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO tasks (task_id, project_id, instruction, revision, status, created_at)
		VALUES ('task-inflight', ?, '运行中任务', 1, 'RUNNING', ?)`, project.ProjectID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO workflow_runs (run_id, project_id, workflow_key, status, step_no, checkpoints, revision, created_at)
		VALUES ('wf-inflight', ?, 'experiment', 'RUNNING', 0, 1, 1, ?)`, project.ProjectID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO script_runs (run_id, project_id, request_id, script_version_id, script_path, script_sha256, timeout_seconds, status, phase, created_at)
		VALUES ('scr-inflight', ?, 'req-scr-inflight', 'ver-scr-1', 'scripts/run.py', 'abc123', 10, 'RUNNING', 'running', ?)`, project.ProjectID, now); err != nil {
		t.Fatal(err)
	}
	storeClosed = true
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	restarted, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()

	afterRestart, err := restarted.readProjectEventsSnapshot(ctx, project.ProjectID, preRestartSeq, 50)
	if err != nil {
		t.Fatal(err)
	}
	wantKinds := map[string]bool{
		projectEventTurnUpdated:   false,
		projectEventTaskUpdated:   false,
		projectEventWorkflowStep:  false,
		projectEventScriptUpdated: false,
	}
	for _, item := range afterRestart.Items {
		var payload map[string]any
		if err := json.Unmarshal(item.Payload, &payload); err != nil {
			t.Fatalf("unmarshal restart event payload: %v", err)
		}
		if payload["status"] == "INTERRUPTED" && payload["reason"] == "server_restart" {
			if _, ok := wantKinds[item.Kind]; ok {
				wantKinds[item.Kind] = true
			}
		}
	}
	for kind, found := range wantKinds {
		if !found {
			t.Fatalf("missing server_restart INTERRUPTED event for %s; got events: %+v", kind, afterRestart.Items)
		}
	}
}
