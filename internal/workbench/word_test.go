package workbench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWordExportKeepsTheSelectedVersion(t *testing.T) {
	python := os.Getenv("WORDEXPORT_TEST_PYTHON")
	if python == "" {
		t.Skip("set WORDEXPORT_TEST_PYTHON to a Python executable with python-docx")
	}
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	project, _, err := store.createProject(ctx, createProjectInput{RequestID: "paper", Title: "监测稿件", TemplateID: "paper"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "paper/监测.md", "", "# 初稿\n\n观测记录。")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.saveWorkspaceDocument(ctx, project.ProjectID, first.Path, first.SHA256, "# 修订稿")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/"
	handler := NewHandler(store, nil, HandlerConfig{WordPython: python})
	check := func(method, versionID, suffix string, want int) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(method, base+versionID+"/word"+suffix, nil))
		if res.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, suffix, res.Code, want, res.Body)
		}
		return res
	}
	created := check(http.MethodPost, first.VersionID, "", http.StatusOK)
	var receipt wordExport
	if err := json.Unmarshal(created.Body.Bytes(), &receipt); err != nil || receipt.SourceSHA256 != first.SHA256 || receipt.Filename != "监测.docx" {
		t.Fatalf("invalid Word export receipt: %v, %+v", err, receipt)
	}
	handler = NewHandler(store, nil, HandlerConfig{})
	cached := check(http.MethodPost, first.VersionID, "", http.StatusOK)
	if !bytes.Equal(created.Body.Bytes(), cached.Body.Bytes()) {
		t.Fatalf("repeat export changed the receipt: %s", cached.Body)
	}
	file := check(http.MethodGet, first.VersionID, "/download", http.StatusOK)
	if file.Header().Get("Content-Type") != wordContentType || file.Body.Len() != receipt.Size ||
		fmt.Sprintf("%x", sha256.Sum256(file.Body.Bytes())) != receipt.SHA256 {
		t.Fatal("the downloaded file differs from the saved receipt")
	}
	check(http.MethodGet, second.VersionID, "/download", http.StatusNotFound)
}

func TestWordExportPresetAndTemplateHTTPValidation(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, _, err := store.createProject(ctx, createProjectInput{RequestID: "word-val-1", Title: "模板校验项目", TemplateID: "paper"})
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := store.createProject(ctx, createProjectInput{RequestID: "word-val-2", Title: "隔离项目", TemplateID: "paper"})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "paper/main.md", "", "# 论文\n\n正文内容。\n")
	if err != nil {
		t.Fatal(err)
	}
	txtMat, _, err := store.saveMaterial(ctx, project.ProjectID, "notes.txt", strings.NewReader("plain text"))
	if err != nil {
		t.Fatal(err)
	}
	otherDocx, _, err := store.saveMaterial(ctx, other.ProjectID, "other-school.docx", bytes.NewReader([]byte("PK\x03\x04stub")))
	if err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(store, nil, HandlerConfig{})
	route := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + doc.VersionID + "/word"

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Invalid preset -> 400
	if rec := post(`{"preset":"invalid_style"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid preset returned %d: %s", rec.Code, rec.Body)
	}
	// Non-docx material -> 422
	if rec := post(`{"preset":"zh_paper","templateMaterialId":"` + txtMat.MaterialID + `"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("non-docx template returned %d: %s", rec.Code, rec.Body)
	}
	// Cross-project docx material -> 404
	if rec := post(`{"preset":"thesis","templateMaterialId":"` + otherDocx.MaterialID + `"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-project template returned %d: %s", rec.Code, rec.Body)
	}
	// Valid preset when WordPython unconfigured -> 503
	if rec := post(`{"preset":"zh_paper"}`); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "CAPABILITY_MISSING") {
		t.Fatalf("unconfigured python returned %d: %s", rec.Code, rec.Body)
	}

	// Optional real Python end-to-end template & cache verification
	python := os.Getenv("WORDEXPORT_TEST_PYTHON")
	if python == "" {
		return
	}
	tplPath := filepath.Join(t.TempDir(), "tpl.docx")
	const makeTpl = `
import sys
from docx import Document
doc = Document()
doc.add_paragraph('标题：{{title}}')
doc.add_paragraph('作者：{{author}}')
doc.add_paragraph('摘要：{{abstract}}')
doc.add_paragraph('{{body}}')
doc.save(sys.argv[1])
`
	if out, err := exec.CommandContext(ctx, python, "-I", "-B", "-c", makeTpl, tplPath).CombinedOutput(); err != nil {
		t.Fatalf("create tpl.docx: %v\n%s", err, out)
	}
	tplBytes, err := os.ReadFile(tplPath)
	if err != nil {
		t.Fatal(err)
	}
	tplMat, _, err := store.saveMaterial(ctx, project.ProjectID, "university-template.docx", bytes.NewReader(tplBytes))
	if err != nil {
		t.Fatal(err)
	}
	corruptMat, _, err := store.saveMaterial(ctx, project.ProjectID, "corrupt-template.docx", bytes.NewReader([]byte("not-a-docx")))
	if err != nil {
		t.Fatal(err)
	}

	pyHandler := NewHandler(store, nil, HandlerConfig{WordPython: python})
	payload := fmt.Sprintf(`{"preset":"thesis","templateMaterialId":%q,"title":"测试论文","author":"李华","abstract":"模板映射摘要"}`, tplMat.MaterialID)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	pyHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("template export returned %d: %s", rec.Code, rec.Body)
	}
	var receipt wordExport
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Preset != "thesis" || receipt.TemplateSHA256 != tplMat.SHA256 || receipt.DownloadURL == "" {
		t.Fatalf("unexpected template word receipt: %+v", receipt)
	}

	// Cache hit even without WordPython configured
	cachedReq := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(payload))
	cachedReq.Header.Set("Content-Type", "application/json")
	cachedRec := httptest.NewRecorder()
	NewHandler(store, nil, HandlerConfig{}).ServeHTTP(cachedRec, cachedReq)
	if cachedRec.Code != http.StatusOK || !bytes.Equal(cachedRec.Body.Bytes(), rec.Body.Bytes()) {
		t.Fatalf("expected cached variant receipt, got %d: %s", cachedRec.Code, cachedRec.Body)
	}

	// Download cached variant
	dlReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+receipt.DownloadURL, nil)
	dlRec := httptest.NewRecorder()
	pyHandler.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || dlRec.Header().Get("X-Word-Preset") != "thesis" || dlRec.Header().Get("X-Template-SHA256") != tplMat.SHA256 {
		t.Fatalf("download variant failed: %d headers=%v", dlRec.Code, dlRec.Header())
	}
	if fmt.Sprintf("%x", sha256.Sum256(dlRec.Body.Bytes())) != receipt.SHA256 {
		t.Fatal("downloaded variant SHA-256 mismatch")
	}

	// Corrupt template returns 422 INVALID_TEMPLATE
	badReq := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(`{"preset":"zh_paper","templateMaterialId":"`+corruptMat.MaterialID+`"}`))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	pyHandler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnprocessableEntity || !strings.Contains(badRec.Body.String(), "INVALID_TEMPLATE") {
		t.Fatalf("corrupt template returned %d: %s", badRec.Code, badRec.Body)
	}
}
