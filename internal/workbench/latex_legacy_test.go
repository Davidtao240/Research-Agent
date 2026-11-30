package workbench

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyLatexPDFSurvivesUpgradeAndBackup(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", workspaceSQLiteURI(filepath.Join(dir, workspaceDatabase), ""))
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(db, 68); err != nil {
		t.Fatal(err)
	}
	const date = "2026-11-27T00:00:00.000000000Z"
	source := []byte("# 冻结稿件\n")
	sourceSHA := computeDigest(source)
	if _, err := db.Exec(`INSERT INTO projects (project_id, request_id, title, created_title, template_id, status, revision, created_at)
		VALUES ('p-legacy', 'request-legacy', '历史稿件', '历史稿件', 'paper', 'READY', 1, ?)`, date); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO workspace_versions (version_id, project_id, path, sha256, size, created_at)
		VALUES ('v-legacy', 'p-legacy', 'paper/draft.md', ?, ?, ?)`, sourceSHA, len(source), date); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, subdir := range []string{"objects", "latex-pdf-cache"} {
		if err := os.Mkdir(filepath.Join(dir, subdir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "objects", sourceSHA), source, 0o600); err != nil {
		t.Fatal(err)
	}
	pdf := buildMinimalMultiPagePDF(2)
	pdfSHA := computeDigest(pdf)
	stem := computeDigest([]byte("latex-last-good-v1\x00p-legacy\x00paper/draft.md"))
	meta, err := json.Marshal(map[string]any{
		"projectId": "p-legacy", "versionId": "v-legacy", "sourcePath": "paper/draft.md", "sourceSha256": sourceSHA,
		"preset": "zh_article", "pdfFilename": "draft.pdf", "pdfSha256": pdfSHA, "pdfSize": len(pdf), "compiledAt": date,
	})
	if err != nil {
		t.Fatal(err)
	}
	for ext, data := range map[string][]byte{".json": meta, ".pdf": pdf} {
		if err := os.WriteFile(filepath.Join(dir, "latex-pdf-cache", stem+ext), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	open := func(path string) *Store {
		t.Helper()
		store, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return store
	}
	read := func(store *Store, endpoint string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+endpoint, nil)
		out := httptest.NewRecorder()
		NewHandler(store, nil, HandlerConfig{}).ServeHTTP(out, req)
		if out.Code != http.StatusOK || !bytes.Equal(out.Body.Bytes(), pdf) || out.Header().Get("X-PDF-SHA256") != pdfSHA || out.Header().Get("X-Source-Version-ID") != "v-legacy" {
			t.Fatalf("legacy PDF download status=%d, headers=%v", out.Code, out.Header())
		}
		return out.Header().Get("X-Artifact-ID")
	}
	const alias = "/api/v1/projects/p-legacy/files/latex-pdf?path=paper%2Fdraft.md"
	store := open(dir)
	id := read(store, alias)
	if id == "" {
		t.Fatal("missing immutable artifact identifier")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = open(dir)
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM latex_pdf_artifacts`).Scan(&count); err != nil || count != 1 || read(store, alias) != id {
		t.Fatalf("reopening changed migrated receipt: count=%d err=%v", count, err)
	}
	var backup bytes.Buffer
	if err := store.writeWorkspaceBackup(ctx, t.TempDir(), &backup); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "restored")
	if err := restoreWorkspace(ctx, bytes.NewReader(backup.Bytes()), int64(backup.Len()), destination, maxRestoreDatabaseBytes); err != nil {
		t.Fatal(err)
	}
	if restored := read(open(destination), latexArtifactPDFURL("p-legacy", id)); restored != id {
		t.Fatalf("restored artifact ID changed: %s", restored)
	}
}
