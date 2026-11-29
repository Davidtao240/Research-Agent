package workbench

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpsDrillQuotaAndBackupSizeLimitRejection(t *testing.T) {
	ctx := t.Context()
	liveDir := t.TempDir()
	store, err := Open(liveDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID: "ops-quota-proj", Title: "运维配额演练项目", TemplateID: "freeform",
	})
	if err != nil {
		t.Fatal(err)
	}
	const docContent = "# 配额演练原稿\n\n保持原库完整。\n"
	savedDoc, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "paper/quota.md", "", docContent)
	if err != nil {
		t.Fatal(err)
	}
	mat, _, err := store.saveMaterial(ctx, project.ProjectID, "notes.txt", strings.NewReader("baseline material"))
	if err != nil {
		t.Fatal(err)
	}

	// Export valid workspace backup for quota limit tests.
	var archive bytes.Buffer
	if err := store.writeWorkspaceBackup(ctx, t.TempDir(), &archive); err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(store, nil, HandlerConfig{})

	// 1. Browser restore upload exceeding 1 GiB limit returns 413 BODY_TOO_LARGE.
	reqTooBig := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/api/v1/workspace-restore", bytes.NewReader(nil))
	reqTooBig.Header.Set("Content-Type", "application/zip")
	reqTooBig.ContentLength = maxRestoreUploadBytes + 1
	resTooBig := httptest.NewRecorder()
	handler.ServeHTTP(resTooBig, reqTooBig)
	if resTooBig.Code != http.StatusRequestEntityTooLarge || !strings.Contains(resTooBig.Body.String(), `"code":"BODY_TOO_LARGE"`) {
		t.Fatalf("expected 413 BODY_TOO_LARGE for oversized restore upload, got %d: %s", resTooBig.Code, resTooBig.Body)
	}

	// 2. Database size quota exceeding limit returns errRestoreDatabaseSize and publishes no directory.
	quotaDest := filepath.Join(t.TempDir(), "quota-rejected")
	err = restoreWorkspace(ctx, bytes.NewReader(archive.Bytes()), int64(archive.Len()), quotaDest, 1024)
	if !errors.Is(err, errRestoreDatabaseSize) {
		t.Fatalf("expected errRestoreDatabaseSize when database exceeds quota, got %v", err)
	}
	if _, statErr := os.Lstat(quotaDest); !os.IsNotExist(statErr) {
		t.Fatalf("quota-rejected restore published destination: %v", statErr)
	}

	// 3. Verify zero leftover staging/restored dirs and original live store is 100% intact.
	if leftovers, _ := filepath.Glob(filepath.Join(liveDir, "restored-*")); len(leftovers) != 0 {
		t.Fatalf("unexpected restored-* leftovers: %v", leftovers)
	}
	if stages, _ := filepath.Glob(filepath.Join(liveDir, ".research-restore-*")); len(stages) != 0 {
		t.Fatalf("unexpected .research-restore-* leftovers: %v", stages)
	}
	gotDoc, err := store.readWorkspaceDocument(savedDoc.WorkspaceFile)
	if err != nil || gotDoc.Content != docContent {
		t.Fatalf("live workspace doc altered after quota rejection: %+v (%v)", gotDoc, err)
	}
	gotMat, err := store.getMaterial(ctx, project.ProjectID, mat.MaterialID)
	if err != nil || gotMat.SHA256 != mat.SHA256 {
		t.Fatalf("live material altered after quota rejection: %+v (%v)", gotMat, err)
	}
}

func TestOpsDrillTruncatedAndCorruptedBackupRejection(t *testing.T) {
	ctx := t.Context()
	liveDir := t.TempDir()
	store, err := Open(liveDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID: "ops-corrupt-proj", Title: "截断与损坏包演练", TemplateID: "freeform",
	})
	if err != nil {
		t.Fatal(err)
	}
	const payload = "# 原始正文\n\n不得被损坏恢复污染。\n"
	doc, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "manuscript.md", "", payload)
	if err != nil {
		t.Fatal(err)
	}
	mat, _, err := store.saveMaterial(ctx, project.ProjectID, "sample.csv", strings.NewReader("id,v\n1,10\n"))
	if err != nil {
		t.Fatal(err)
	}

	var validBuf bytes.Buffer
	if err := store.writeWorkspaceBackup(ctx, t.TempDir(), &validBuf); err != nil {
		t.Fatal(err)
	}
	validArchive := validBuf.Bytes()

	// Helper to rebuild ZIP with one corrupted member.
	corruptMember := func(targetName string) []byte {
		t.Helper()
		zr, err := zip.NewReader(bytes.NewReader(validArchive), int64(len(validArchive)))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		zw := zip.NewWriter(&out)
		for _, entry := range zr.File {
			if entry.Name == targetName {
				rc, err := entry.Open()
				if err != nil {
					t.Fatal(err)
				}
				raw, err := io.ReadAll(rc)
				_ = rc.Close()
				if err != nil {
					t.Fatal(err)
				}
				if len(raw) > 0 {
					raw[len(raw)/2] ^= 0xFF
				}
				w, err := zw.CreateHeader(&zip.FileHeader{Name: entry.Name, Method: zip.Store})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.Write(raw); err != nil {
					t.Fatal(err)
				}
			} else if err := zw.Copy(entry); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}

	badArchives := []struct {
		name string
		data []byte
	}{
		{"truncated_half", validArchive[:len(validArchive)/2]},
		{"truncated_eocd", validArchive[:len(validArchive)-12]},
		{"corrupted_database", corruptMember(workspaceDatabase)},
		{"corrupted_object", corruptMember("objects/" + mat.SHA256)},
	}

	handler := NewHandler(store, nil, HandlerConfig{})
	workRoot := t.TempDir()

	for _, tc := range badArchives {
		t.Run(tc.name, func(t *testing.T) {
			// CLI restore path rejects and leaves zero destination or staging directories.
			archiveFile := filepath.Join(workRoot, tc.name+".zip")
			if err := os.WriteFile(archiveFile, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			cliDest := filepath.Join(workRoot, "dest-"+tc.name)
			if err := RestoreWorkspace(ctx, archiveFile, cliDest); err == nil {
				t.Fatalf("%s: CLI RestoreWorkspace unexpectedly succeeded", tc.name)
			}
			if _, err := os.Lstat(cliDest); !os.IsNotExist(err) {
				t.Fatalf("%s: failed CLI restore created destination %s", tc.name, cliDest)
			}
			if cliStages, _ := filepath.Glob(filepath.Join(workRoot, ".research-restore-*")); len(cliStages) != 0 {
				t.Fatalf("%s: failed CLI restore left staging dirs: %v", tc.name, cliStages)
			}

			// HTTP upload restore path returns 422 INVALID_BACKUP and leaves zero leftovers in liveDir.
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/api/v1/workspace-restore", bytes.NewReader(tc.data))
			req.Header.Set("Content-Type", "application/zip")
			req.ContentLength = int64(len(tc.data))
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != http.StatusUnprocessableEntity || !strings.Contains(res.Body.String(), `"code":"INVALID_BACKUP"`) {
				t.Fatalf("%s: expected 422 INVALID_BACKUP, got %d: %s", tc.name, res.Code, res.Body)
			}
		})
	}

	// Confirm zero contamination in live workspace directory and database.
	if leftovers, _ := filepath.Glob(filepath.Join(liveDir, "restored-*")); len(leftovers) != 0 {
		t.Fatalf("corrupt restores left restored-* dirs: %v", leftovers)
	}
	if stages, _ := filepath.Glob(filepath.Join(liveDir, ".research-restore-*")); len(stages) != 0 {
		t.Fatalf("corrupt restores left staging dirs: %v", stages)
	}
	liveDoc, err := store.readWorkspaceDocument(doc.WorkspaceFile)
	if err != nil || liveDoc.Content != payload {
		t.Fatalf("live document corrupted: %+v (%v)", liveDoc, err)
	}
}

func TestOpsDrillSoftwarePDFCacheVersionLockingAndEviction(t *testing.T) {
	ctx := t.Context()
	workspaceDir := t.TempDir()
	store := &Store{objectsDir: filepath.Join(workspaceDir, "objects")}

	origEngine := softwarePDFEngineIdentity
	t.Cleanup(func() { softwarePDFEngineIdentity = origEngine })

	fontA := []byte("fixture-font-v1-bytes")
	fontB := []byte("fixture-font-v2-bytes")
	srcA := softwarePDFSource{
		projectID: "p1", artifactID: "art-1", title: "测试软件", version: "V1.0", kind: "program", text: "package main\nfunc main(){}\n",
	}
	srcB := softwarePDFSource{
		projectID: "p1", artifactID: "art-2", title: "测试软件", version: "V1.0", kind: "program", text: "package main\nfunc main(){}\n",
	}

	// 1. Version locking across (artifact, font, renderVersion).
	softwarePDFEngineIdentity = "gopdf@v0.38.6:render-v1"
	keyA1 := srcA.cacheKey(fontA) + softwarePDFCacheSuffix
	keyB1 := srcB.cacheKey(fontA) + softwarePDFCacheSuffix
	keyAFontB := srcA.cacheKey(fontB) + softwarePDFCacheSuffix

	softwarePDFEngineIdentity = "gopdf@v0.39.0:render-v2"
	keyARenderV2 := srcA.cacheKey(fontA) + softwarePDFCacheSuffix

	keys := map[string]string{
		"artA+fontA+v1": keyA1,
		"artB+fontA+v1": keyB1,
		"artA+fontB+v1": keyAFontB,
		"artA+fontA+v2": keyARenderV2,
	}
	seenKeys := make(map[string]string, len(keys))
	for label, k := range keys {
		if prev, dup := seenKeys[k]; dup {
			t.Fatalf("cache key collision between %s and %s: %s", prev, label, k)
		}
		seenKeys[k] = label
	}

	bodyV1 := []byte("%PDF-1.7\nrender-v1\n")
	bodyV2 := []byte("%PDF-1.7\nrender-v2\n")
	if err := store.saveCachedSoftwarePDF(ctx, keyA1, bodyV1, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.saveCachedSoftwarePDF(ctx, keyARenderV2, bodyV2, 2); err != nil {
		t.Fatal(err)
	}
	if got, pages := store.findCachedSoftwarePDF(ctx, keyA1); !bytes.Equal(got, bodyV1) || pages != 1 {
		t.Fatalf("render-v1 cache entry altered: pages=%d body=%q", pages, got)
	}
	if got, pages := store.findCachedSoftwarePDF(ctx, keyARenderV2); !bytes.Equal(got, bodyV2) || pages != 2 {
		t.Fatalf("render-v2 cache entry mismatch: pages=%d body=%q", pages, got)
	}
	if got, _ := store.findCachedSoftwarePDF(ctx, keyAFontB); got != nil {
		t.Fatalf("different font unexpectedly hit cache")
	}

	// 2. Safe oldest-first eviction at maxSoftwarePDFCacheFiles capacity without touching unmanaged files.
	evictStore := &Store{objectsDir: filepath.Join(t.TempDir(), "objects")}
	root, err := evictStore.openSoftwarePDFCache(true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Unmanaged sentinel file in cache directory must never be touched by eviction.
	const sentinelName = "operator-note.txt"
	const sentinelBody = "keep unmanaged file"
	if err := root.WriteFile(sentinelName, []byte(sentinelBody), 0o600); err != nil {
		t.Fatal(err)
	}

	cacheDirPath := filepath.Join(filepath.Dir(evictStore.objectsDir), softwarePDFCacheDirectory)
	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	oldestName := fmt.Sprintf("%064x", 0) + softwarePDFCacheSuffix
	newestPreName := fmt.Sprintf("%064x", maxSoftwarePDFCacheFiles-1) + softwarePDFCacheSuffix

	for i := range maxSoftwarePDFCacheFiles {
		name := fmt.Sprintf("%064x", i) + softwarePDFCacheSuffix
		entryBody := []byte(fmt.Sprintf("%%PDF-1.7\nentry-%d\n", i))
		var header [cachedPDFHeaderSize]byte
		binary.BigEndian.PutUint32(header[:4], 1)
		copy(header[4:], cachedPDFDigest(name, header[:4], entryBody))
		record := append(header[:], entryBody...)
		if err := root.WriteFile(name, record, 0o600); err != nil {
			t.Fatalf("seed cache entry %d: %v", i, err)
		}
		ts := baseTime.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(filepath.Join(cacheDirPath, name), ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	freshName := strings.Repeat("e", 64) + softwarePDFCacheSuffix
	freshBody := []byte("%PDF-1.7\nfresh-after-eviction\n")
	if err := evictStore.saveCachedSoftwarePDF(ctx, freshName, freshBody, 3); err != nil {
		t.Fatalf("saveCachedSoftwarePDF at capacity failed: %v", err)
	}

	usage, err := evictStore.softwarePDFCacheUsage(ctx, false)
	if err != nil || usage.count != maxSoftwarePDFCacheFiles {
		t.Fatalf("expected cache count=%d after safe eviction, got %+v (%v)", maxSoftwarePDFCacheFiles, usage, err)
	}
	// Oldest record should have been evicted.
	if got, _ := evictStore.findCachedSoftwarePDF(ctx, oldestName); got != nil {
		t.Fatalf("expected oldest cache record %s to be evicted", oldestName)
	}
	// Freshly added record and newest pre-existing record must remain valid.
	if got, pages := evictStore.findCachedSoftwarePDF(ctx, freshName); !bytes.Equal(got, freshBody) || pages != 3 {
		t.Fatalf("fresh cache record not persisted after eviction: pages=%d body=%q", pages, got)
	}
	if got, pages := evictStore.findCachedSoftwarePDF(ctx, newestPreName); got == nil || pages != 1 {
		t.Fatalf("newer existing cache record was wrongly evicted")
	}
	// Unmanaged sentinel file must remain intact.
	if gotSentinel, err := root.ReadFile(sentinelName); err != nil || string(gotSentinel) != sentinelBody {
		t.Fatalf("unmanaged file in cache dir was altered: %q (%v)", gotSentinel, err)
	}
}

func TestOpsDrillCrossVersionUpgradeAndRollbackSnapshot(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()

	// Part A: Schema v50 backup -> restore -> upgrade to v68 preserving history + supporting v68 features.
	v50Dir := filepath.Join(root, "v50-source")
	if err := os.MkdirAll(filepath.Join(v50Dir, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	v50DB, err := sql.Open("sqlite", filepath.Join(v50Dir, workspaceDatabase))
	if err != nil {
		t.Fatal(err)
	}
	v50DB.SetMaxOpenConns(1)
	if err := migrate(v50DB, 50); err != nil {
		t.Fatal(err)
	}
	v50Store := &Store{db: v50DB, objectsDir: filepath.Join(v50Dir, "objects")}
	p50, _, err := v50Store.createProject(ctx, createProjectInput{RequestID: "v50-proj", Title: "第50版历史课题", TemplateID: "freeform"})
	if err != nil {
		t.Fatal(err)
	}
	doc50, err := v50Store.saveWorkspaceDocument(ctx, p50.ProjectID, "notes/v50.md", "", "# v50 原始记录\n")
	if err != nil {
		t.Fatal(err)
	}
	var v50Archive bytes.Buffer
	if err := v50Store.writeWorkspaceBackup(ctx, t.TempDir(), &v50Archive); err != nil {
		t.Fatal(err)
	}
	_ = v50DB.Close()

	v50ArchivePath := filepath.Join(root, "v50-backup.zip")
	if err := os.WriteFile(v50ArchivePath, v50Archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	v50RestoredDir := filepath.Join(root, "v50-upgraded")
	if err := RestoreWorkspace(ctx, v50ArchivePath, v50RestoredDir); err != nil {
		t.Fatal(err)
	}
	upgraded50, err := Open(v50RestoredDir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded50.Close()

	var ver50 int
	if err := upgraded50.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&ver50); err != nil || ver50 != workspaceSchemaVersion {
		t.Fatalf("expected v50 upgraded to %d, got %d (%v)", workspaceSchemaVersion, ver50, err)
	}
	if gotDoc, err := upgraded50.readWorkspaceDocument(doc50.WorkspaceFile); err != nil || gotDoc.Content != "# v50 原始记录\n" {
		t.Fatalf("v50 historical document lost: %+v (%v)", gotDoc, err)
	}
	if _, created, err := upgraded50.upsertPushSubscription(ctx, "https://push.example.com/from-v50", "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", "BTBZMqHH6r4Tts7J_aSIgg"); err != nil || !created {
		t.Fatalf("v50->v68 upgraded store failed v68 push subscription write: created=%v err=%v", created, err)
	}

	// Part B: Schema v63 pre-upgrade snapshot -> in-place upgrade to v68 + writes -> independent rollback from snapshot.
	v63Dir := filepath.Join(root, "v63-live")
	if err := os.MkdirAll(filepath.Join(v63Dir, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	v63DB, err := sql.Open("sqlite", filepath.Join(v63Dir, workspaceDatabase))
	if err != nil {
		t.Fatal(err)
	}
	v63DB.SetMaxOpenConns(1)
	if err := migrate(v63DB, 63); err != nil {
		t.Fatal(err)
	}
	v63Store := &Store{db: v63DB, objectsDir: filepath.Join(v63Dir, "objects")}
	p63, _, err := v63Store.createProject(ctx, createProjectInput{RequestID: "v63-proj", Title: "第63版升级回退演练", TemplateID: "paper"})
	if err != nil {
		t.Fatal(err)
	}
	const v1Content = "# 第 1 版稿件\n\n升级前基准版本。\n"
	docV1, err := v63Store.saveWorkspaceDocument(ctx, p63.ProjectID, "paper/draft.md", "", v1Content)
	if err != nil {
		t.Fatal(err)
	}
	mat63, _, err := v63Store.saveMaterial(ctx, p63.ProjectID, "baseline.csv", strings.NewReader("k,v\na,1\n"))
	if err != nil {
		t.Fatal(err)
	}

	// Take pre-upgrade snapshot before upgrading v63Dir to v68.
	var preUpgradeBuf bytes.Buffer
	if err := v63Store.writeWorkspaceBackup(ctx, t.TempDir(), &preUpgradeBuf); err != nil {
		t.Fatal(err)
	}
	_ = v63DB.Close()

	preSnapshotPath := filepath.Join(root, "v63-pre-upgrade.zip")
	if err := os.WriteFile(preSnapshotPath, preUpgradeBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// Upgrade v63Dir in place to v68 and perform post-upgrade writes.
	live68, err := Open(v63Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer live68.Close()

	const v2Content = "# 第 2 版稿件\n\n升级至 v68 后的新改动。\n"
	if _, err := live68.saveWorkspaceDocument(ctx, p63.ProjectID, docV1.Path, docV1.SHA256, v2Content); err != nil {
		t.Fatal(err)
	}
	if _, _, err := live68.upsertPushSubscription(ctx, "https://push.example.com/v68-live", "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", "BTBZMqHH6r4Tts7J_aSIgg"); err != nil {
		t.Fatal(err)
	}

	// Rollback drill: restore pre-upgrade snapshot into an independent rollback directory.
	rollbackDir := filepath.Join(root, "v63-rollback")
	if err := RestoreWorkspace(ctx, preSnapshotPath, rollbackDir); err != nil {
		t.Fatal(err)
	}

	// Verify restored snapshot database is authentically at schema v63 before Open().
	rawRollbackDB, err := sql.Open("sqlite", workspaceSQLiteURI(filepath.Join(rollbackDir, workspaceDatabase), "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	var rawVer int
	err = rawRollbackDB.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&rawVer)
	_ = rawRollbackDB.Close()
	if err != nil || rawVer != 63 {
		t.Fatalf("expected rollback snapshot raw schema 63, got %d (%v)", rawVer, err)
	}

	// Open rollback directory and confirm pre-upgrade data state (v1 doc, original material, zero v68 push subscriptions).
	rolledBack, err := Open(rollbackDir)
	if err != nil {
		t.Fatal(err)
	}
	defer rolledBack.Close()

	rbLatest, err := rolledBack.workspaceFile(ctx, p63.ProjectID, docV1.Path)
	if err != nil {
		t.Fatal(err)
	}
	rbDoc, err := rolledBack.readWorkspaceDocument(rbLatest)
	if err != nil || rbDoc.Content != v1Content {
		t.Fatalf("rollback directory did not preserve v1 baseline: %+v (%v)", rbDoc, err)
	}
	if rbMat, err := rolledBack.getMaterial(ctx, p63.ProjectID, mat63.MaterialID); err != nil || rbMat.SHA256 != mat63.SHA256 {
		t.Fatalf("rollback directory lost baseline material: %+v (%v)", rbMat, err)
	}
	if subCount, err := rolledBack.countPushSubscriptions(ctx); err != nil || subCount != 0 {
		t.Fatalf("rollback directory should have 0 push subscriptions, got %d (%v)", subCount, err)
	}

	// Confirm the upgraded live68 workspace remains untouched and retains v2 doc and its subscription.
	liveLatest, err := live68.workspaceFile(ctx, p63.ProjectID, docV1.Path)
	if err != nil {
		t.Fatal(err)
	}
	liveDoc, err := live68.readWorkspaceDocument(liveLatest)
	if err != nil || liveDoc.Content != v2Content {
		t.Fatalf("live v68 workspace was affected by rollback restore: %+v (%v)", liveDoc, err)
	}
	if liveCount, err := live68.countPushSubscriptions(ctx); err != nil || liveCount != 1 {
		t.Fatalf("live v68 workspace lost subscription after rollback drill: %d (%v)", liveCount, err)
	}
}
