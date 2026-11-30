package workbench

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"research-agent/internal/literature"
)

func createLatexStubScript(t *testing.T, name, windowsBody, unixBody string) string {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		p := filepath.Join(dir, name+".cmd")
		if err := os.WriteFile(p, []byte("@echo off\r\n"+windowsBody+"\r\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := filepath.Join(dir, name+".sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+unixBody+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLatexExportPresetsAndZip(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "req-latex-1",
		Title:      "LaTeX 导出验证项目",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherProject, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "req-latex-other",
		Title:      "隔离项目",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}

	work := literature.Work{
		DOI:     "10.1000/test.2026",
		Title:   "Deterministic Export Study",
		Authors: []string{"Li, Wei"},
		Journal: "Journal of Research",
		Year:    2026,
	}
	if _, _, err := store.saveCitation(ctx, project.ProjectID, work); err != nil {
		t.Fatal(err)
	}
	citeKey := citationKey(work.DOI)

	markdown := strings.Join([]string{
		"# 测试论文标题",
		"",
		"## 摘要",
		"本文研究行内公式 $E = mc^2$ 与文献引用 [@" + citeKey + "]。",
		"关键词：研究工作台；LaTeX 导出",
		"",
		"## 引言",
		"独立公式如下：",
		"$$",
		"\\sum_{i=1}^{n} x_i = S",
		"$$",
		"",
		"| 指标 | 数值 |",
		"| --- | --- |",
		"| 精度 | 98.5% |",
		"| 召回 | 96.2% |",
		"",
		"```python",
		"def run(x): return x + 1",
		"```",
		"",
		"图 1：实验框架示意图",
	}, "\n")

	doc, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "paper/main.md", "", markdown)
	if err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(store, nil, HandlerConfig{})
	route := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + doc.VersionID + "/latex"

	presets := []struct {
		preset string
		expect []string
	}{
		{
			preset: "zh_article",
			expect: []string{`\documentclass[11pt,a4paper]{ctexart}`, `\section{引言}`, `\begin{abstract}`, `$E = mc^2$`, `\sum_{i=1}^{n} x_i = S`, `\toprule`, `\midrule`, `\bottomrule`, `\cite{` + citeKey + `}`, `\bibliography{references}`},
		},
		{
			preset: "en_conference",
			expect: []string{`\documentclass[10pt,twocolumn,letterpaper]{article}`, `\usepackage{times}`, `\section{引言}`},
		},
		{
			preset: "zh_thesis",
			expect: []string{`\documentclass[12pt,a4paper]{ctexrep}`, `\tableofcontents`, `\chapter{引言}`},
		},
		{
			preset: "modeling_contest",
			expect: []string{`\documentclass[12pt,a4paper]{ctexart}`, `\usepackage{float}`, `\begin{lstlisting}`},
		},
	}

	for _, tc := range presets {
		t.Run(tc.preset, func(t *testing.T) {
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(`{"preset":"`+tc.preset+`","compilePdf":false}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("preset %s returned %d: %s", tc.preset, rec.Code, rec.Body)
			}
			var resp latexExportResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.VersionID != doc.VersionID || resp.SourceSHA256 != doc.SHA256 || resp.Preset != tc.preset || resp.TexFilename != "main.tex" || len(resp.TexSHA256) != 64 {
				t.Fatalf("unexpected export metadata: %+v", resp)
			}
			if !strings.Contains(resp.TexContent, "% Source-Version-ID: "+doc.VersionID) || !strings.Contains(resp.TexContent, "% Source-SHA256: "+doc.SHA256) {
				t.Fatalf("missing provenance comments:\n%s", resp.TexContent)
			}
			if !strings.Contains(resp.BibContent, citeKey) {
				t.Fatalf("bibContent missing citation key %s:\n%s", citeKey, resp.BibContent)
			}
			for _, want := range tc.expect {
				if !strings.Contains(resp.TexContent, want) {
					t.Fatalf("preset %s tex missing %q:\n%s", tc.preset, want, resp.TexContent)
				}
			}
		})
	}

	// ZIP download includes main.tex and references.bib
	zipReq := httptest.NewRequestWithContext(ctx, http.MethodPost, route+"/zip", strings.NewReader(`{"preset":"zh_article"}`))
	zipReq.Header.Set("Content-Type", "application/json")
	zipRec := httptest.NewRecorder()
	handler.ServeHTTP(zipRec, zipReq)
	if zipRec.Code != http.StatusOK || zipRec.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("zip export failed: %d %s", zipRec.Code, zipRec.Body)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		names[f.Name] = string(data)
	}
	if _, ok := names["main.tex"]; !ok {
		t.Fatalf("zip missing main.tex: %v", names)
	}
	if !strings.Contains(names["references.bib"], citeKey) {
		t.Fatalf("zip missing references.bib content")
	}

	// Project isolation
	otherRoute := "http://127.0.0.1" + projectsPath + "/" + otherProject.ProjectID + "/files/versions/" + doc.VersionID + "/latex"
	isoReq := httptest.NewRequestWithContext(ctx, http.MethodPost, otherRoute, strings.NewReader(`{"preset":"zh_article"}`))
	isoReq.Header.Set("Content-Type", "application/json")
	isoRec := httptest.NewRecorder()
	handler.ServeHTTP(isoRec, isoReq)
	if isoRec.Code != http.StatusNotFound {
		t.Fatalf("cross-project access returned %d, want 404", isoRec.Code)
	}
}

func TestLatexExportCompileMissingCapabilityAndDiagnostics(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "req-latex-compile",
		Title:      "编译诊断项目",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}
	originalContent := "# 标题\n\n## 引言\n正文段落。\n"
	doc, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "paper/draft.md", "", originalContent)
	if err != nil {
		t.Fatal(err)
	}
	route := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + doc.VersionID + "/latex"

	// 1) Unconfigured RESEARCH_LATEX_BIN -> 503 CAPABILITY_MISSING
	t.Run("unconfigured returns 503", func(t *testing.T) {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(`{"preset":"zh_article","compilePdf":true}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		NewHandler(store, nil, HandlerConfig{}).ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "CAPABILITY_MISSING") {
			t.Fatalf("expected 503 CAPABILITY_MISSING, got %d: %s", rec.Code, rec.Body)
		}
	})

	// 2) Stub compiler failing with TeX log -> returns diagnostics without modifying saved document
	t.Run("compile error returns structured diagnostics", func(t *testing.T) {
		failStub := createLatexStubScript(t, "fake-xelatex-fail",
			"echo ! Undefined control sequence.\r\necho l.21 \\unknownmacro\r\nexit /b 1",
			"echo '! Undefined control sequence.'\necho 'l.21 \\unknownmacro'\nexit 1",
		)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(`{"preset":"zh_article","compilePdf":true}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		NewHandler(store, nil, HandlerConfig{LatexBin: failStub}).ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 with diagnostics, got %d: %s", rec.Code, rec.Body)
		}
		var resp latexExportResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Compiled || len(resp.Diagnostics) == 0 || resp.Diagnostics[0].Line != 21 || !strings.Contains(resp.Diagnostics[0].Message, "Undefined control sequence") {
			t.Fatalf("unexpected compile failure response: %+v", resp)
		}
		// Ensure saved document was NOT modified
		after, err := store.workspaceFile(ctx, project.ProjectID, "paper/draft.md")
		if err != nil || after.SHA256 != doc.SHA256 {
			t.Fatalf("saved workspace file changed after failed compile: %+v (%v)", after, err)
		}
	})

	// 3) Stub compiler succeeding (writes main.pdf and checks -no-shell-escape)
	t.Run("compile success returns pdf", func(t *testing.T) {
		okStub := createLatexStubScript(t, "fake-xelatex-ok",
			"echo %* | findstr /C:\"-no-shell-escape\" >nul || exit /b 2\r\necho %%PDF-1.4 stub>main.pdf\r\nexit /b 0",
			"echo \"$*\" | grep -q -- '-no-shell-escape' || exit 2\nprintf '%%PDF-1.4 stub' > main.pdf\nexit 0",
		)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(`{"preset":"zh_article","compilePdf":true}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		NewHandler(store, nil, HandlerConfig{LatexBin: okStub}).ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body)
		}
		var resp latexExportResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.Compiled || resp.PdfSize == 0 || len(resp.PdfSHA256) != 64 || resp.PdfFilename != "draft.pdf" {
			t.Fatalf("unexpected compile success response: %+v", resp)
		}
		decoded, err := base64.StdEncoding.DecodeString(resp.PdfBase64)
		if err != nil || !strings.HasPrefix(string(decoded), "%PDF-1.4") {
			t.Fatalf("unexpected decoded pdf: %q (%v)", string(decoded), err)
		}
	})

	// 4) Direct log parser unit test
	t.Run("parseLatexLog parses errors and warnings", func(t *testing.T) {
		sampleLog := strings.Join([]string{
			"This is XeTeX, Version 3.141592653",
			"! Missing $ inserted.",
			"<inserted text>",
			"l.42 a_b",
			"main.tex:55: Extra }, or forgotten $.",
			"LaTeX Warning: Reference `fig:1' on page 2 undefined on input line 68.",
		}, "\n")
		diags := parseLatexLog(sampleLog)
		if len(diags) != 3 {
			t.Fatalf("expected 3 diagnostics, got %d: %+v", len(diags), diags)
		}
		if diags[0].Line != 42 || diags[1].Line != 55 || diags[2].Line != 68 {
			t.Fatalf("unexpected diagnostic lines: %+v", diags)
		}
	})
}

func TestLatexExportPreservesLastGoodPDFOnCompileFailure(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "req-latex-recovery",
		Title:      "LaTeX 失败保留成品项目",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherProject, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "req-latex-recovery-other",
		Title:      "隔离项目",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}

	v1, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "paper/recovery.md", "", "# 第一版论文\n\n## 引言\n第一版正常内容。\n")
	if err != nil {
		t.Fatal(err)
	}

	// Step 1: Compile v1 successfully -> persists lastGoodPdf
	okStub := createLatexStubScript(t, "fake-xelatex-good",
		"echo %* | findstr /C:\"-no-shell-escape\" >nul || exit /b 2\r\necho %%PDF-1.4 v1-good-artifact>main.pdf\r\nexit /b 0",
		"echo \"$*\" | grep -q -- '-no-shell-escape' || exit 2\nprintf '%%PDF-1.4 v1-good-artifact' > main.pdf\nexit 0",
	)
	v1Route := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + v1.VersionID + "/latex"
	req1 := httptest.NewRequestWithContext(ctx, http.MethodPost, v1Route, strings.NewReader(`{"preset":"zh_article","compilePdf":true}`))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	NewHandler(store, nil, HandlerConfig{LatexBin: okStub}).ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("v1 compile returned %d: %s", rec1.Code, rec1.Body)
	}
	var resp1 latexExportResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if !resp1.Compiled || resp1.LastGoodPDF == nil || resp1.LastGoodPDF.VersionID != v1.VersionID || resp1.LastGoodPDF.PdfSHA256 != resp1.PdfSHA256 {
		t.Fatalf("expected v1 compile to record lastGoodPdf, got: %+v", resp1)
	}

	// Step 2: Save v2 with an explicit path that has a same-named project material.
	if _, _, err := store.saveMaterial(ctx, project.ProjectID, "chart.png", bytes.NewReader(makeTestPNGBytes(t, 1, 2, 3))); err != nil {
		t.Fatal(err)
	}
	v2, err := store.saveWorkspaceDocument(ctx, project.ProjectID, v1.Path, v1.SHA256, "# 第二版论文\n\n## 实验\n![实验图](./chart.png)\n")
	if err != nil {
		t.Fatal(err)
	}
	v2Route := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + v2.VersionID + "/latex"
	req2 := httptest.NewRequestWithContext(ctx, http.MethodPost, v2Route, strings.NewReader(`{"preset":"zh_article","compilePdf":true}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	failHandler := NewHandler(store, nil, HandlerConfig{LatexBin: okStub})
	failHandler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("v2 compile failure returned %d: %s", rec2.Code, rec2.Body)
	}
	var resp2 latexExportResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.Compiled || resp2.ArtifactID != "" || resp2.CompileError == "" || len(resp2.Assets) != 0 || len(resp2.Diagnostics) != 1 ||
		resp2.Diagnostics[0].SourceLine != 4 || !strings.Contains(resp2.Diagnostics[0].Message, "./chart.png") ||
		strings.Contains(resp2.TexContent, `\includegraphics`) {
		t.Fatalf("expected unresolved explicit image path and source-line diagnostic, got: %+v", resp2)
	}
	if resp2.LastGoodPDF == nil || resp2.LastGoodPDF.VersionID != v1.VersionID || resp2.LastGoodPDF.SourceSHA256 != v1.SHA256 || resp2.LastGoodPDF.PdfSHA256 != resp1.PdfSHA256 {
		t.Fatalf("expected lastGoodPdf to preserve v1 artifact, got: %+v", resp2.LastGoodPDF)
	}

	// Step 3: Download preserved lastGoodPdf via GET /files/latex-pdf?path=...
	dlReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+resp2.LastGoodPDF.PdfURL, nil)
	dlRec := httptest.NewRecorder()
	failHandler.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || dlRec.Header().Get("Content-Type") != "application/pdf" ||
		dlRec.Header().Get("X-Source-Version-ID") != v1.VersionID ||
		dlRec.Header().Get("X-Source-SHA256") != v1.SHA256 ||
		dlRec.Header().Get("X-PDF-SHA256") != resp1.PdfSHA256 ||
		!strings.HasPrefix(dlRec.Body.String(), "%PDF-1.4 v1-good-artifact") {
		t.Fatalf("preserved PDF download mismatch: code=%d headers=%v body=%q", dlRec.Code, dlRec.Header(), dlRec.Body.String())
	}

	// Step 4: Verify SHA-256 mismatch -> 409, invalid path -> 400, cross-project -> 404
	badShaReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+resp2.LastGoodPDF.PdfURL, nil)
	badShaReq.Header.Set("X-PDF-SHA256", strings.Repeat("0", 64))
	badShaRec := httptest.NewRecorder()
	failHandler.ServeHTTP(badShaRec, badShaReq)
	if badShaRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on PDF SHA mismatch, got %d", badShaRec.Code)
	}

	badPathReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+projectsPath+"/"+project.ProjectID+"/files/latex-pdf?path=../escape.md", nil)
	badPathRec := httptest.NewRecorder()
	failHandler.ServeHTTP(badPathRec, badPathReq)
	if badPathRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid path, got %d", badPathRec.Code)
	}

	isoReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+projectsPath+"/"+otherProject.ProjectID+"/files/latex-pdf?path=paper/recovery.md", nil)
	isoRec := httptest.NewRecorder()
	failHandler.ServeHTTP(isoRec, isoReq)
	if isoRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on cross-project latex-pdf download, got %d", isoRec.Code)
	}
}

func makeTestPNGBytes(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLatexAssetBundlingMultiPassAndMissingDiagnostics(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "req-latex-a4",
		Title:      "LaTeX 图件与多遍编译项目",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}

	pngBytes := makeTestPNGBytes(t, 20, 120, 220)
	mat, _, err := store.saveMaterial(ctx, project.ProjectID, "chart.png", bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatal(err)
	}

	work := literature.Work{
		DOI:     "10.1000/a4.2026",
		Title:   "Multi-Pass LaTeX Delivery",
		Authors: []string{"Zhang, Min"},
		Journal: "Journal of Systems",
		Year:    2026,
	}
	if _, _, err := store.saveCitation(ctx, project.ProjectID, work); err != nil {
		t.Fatal(err)
	}
	citeKey := citationKey(work.DOI)

	markdownV1 := strings.Join([]string{
		"# 含图件与目录的测试论文",
		"",
		"## 摘要",
		"测试公式 $a^2 + b^2 = c^2$。",
		"",
		"## 引言",
		"实验结构如下：",
		"![实验框架图](materials/chart.png)",
		"",
		"## 实验结果",
		"```text",
		"citation example \\cite{" + citeKey + "}",
		"```",
		"",
		"$$",
		"\\int_0^1 x^2 dx = \\frac{1}{3}",
		"$$",
	}, "\n")
	v1, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "paper/full.md", "", markdownV1)
	if err != nil {
		t.Fatal(err)
	}

	// Stub checks that figures/fig-01-chart.png exists in compile dir and counts passes via pass-count.txt
	passLog := filepath.Join(t.TempDir(), "passes.txt")
	multiPassStub := createLatexStubScript(t, "fake-xelatex-multipass",
		"if not exist \"figures\\fig-01-chart.png\" exit /b 3\r\necho pass>>\""+passLog+"\"\r\necho %%PDF-1.4 v1-with-chart>main.pdf\r\nexit /b 0",
		"test -f figures/fig-01-chart.png || exit 3\necho pass >> \""+passLog+"\"\nprintf '%%PDF-1.4 v1-with-chart' > main.pdf\nexit 0",
	)
	handler := NewHandler(store, nil, HandlerConfig{LatexBin: multiPassStub})
	v1Route := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + v1.VersionID + "/latex"

	// 1) ZIP includes real PNG asset, references.bib, and main.tex with active \includegraphics & \tableofcontents
	zipReq := httptest.NewRequestWithContext(ctx, http.MethodPost, v1Route+"/zip", strings.NewReader(`{"preset":"zh_article"}`))
	zipReq.Header.Set("Content-Type", "application/json")
	zipRec := httptest.NewRecorder()
	handler.ServeHTTP(zipRec, zipReq)
	if zipRec.Code != http.StatusOK {
		t.Fatalf("zip returned %d: %s", zipRec.Code, zipRec.Body)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	zipFiles := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		zipFiles[f.Name] = data
	}
	texText := string(zipFiles["full.tex"])
	if !strings.Contains(texText, `\includegraphics[width=0.82\linewidth]{figures/fig-01-chart.png}`) {
		t.Fatalf("expected active includegraphics in tex:\n%s", texText)
	}
	if strings.Contains(texText, `% \includegraphics`) {
		t.Fatalf("tex should not emit commented includegraphics:\n%s", texText)
	}
	if !strings.Contains(texText, `\tableofcontents`) {
		t.Fatalf("expected \\tableofcontents for multi-section doc:\n%s", texText)
	}
	if !bytes.Equal(zipFiles["figures/fig-01-chart.png"], pngBytes) {
		t.Fatalf("zip figures/fig-01-chart.png bytes mismatch (got %d bytes, want %d)", len(zipFiles["figures/fig-01-chart.png"]), len(pngBytes))
	}

	// 2) Compile v1 -> verifies image exists in compile temp dir and multi-pass ran (>= 2 passes for TOC)
	cReq := httptest.NewRequestWithContext(ctx, http.MethodPost, v1Route, strings.NewReader(`{"preset":"zh_article","compilePdf":true}`))
	cReq.Header.Set("Content-Type", "application/json")
	cRec := httptest.NewRecorder()
	handler.ServeHTTP(cRec, cReq)
	if cRec.Code != http.StatusOK {
		t.Fatalf("v1 compile returned %d: %s", cRec.Code, cRec.Body)
	}
	var resp1 latexExportResponse
	if err := json.Unmarshal(cRec.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if !resp1.Compiled || len(resp1.Assets) != 1 || resp1.Assets[0].SHA256 != mat.SHA256 || resp1.Assets[0].SourceID != mat.MaterialID {
		t.Fatalf("unexpected v1 compile response or locked assets: %+v", resp1)
	}
	passesRaw, err := os.ReadFile(passLog)
	if err != nil {
		t.Fatal(err)
	}
	passCount := len(strings.Split(strings.TrimSpace(string(passesRaw)), "\n"))
	if passCount < 2 {
		t.Fatalf("expected bounded multi-pass compilation (>=2 passes for TOC), got %d", passCount)
	}

	// 3) Save v2 referencing a missing image at Markdown line 8 -> compile fails with exact sourceLine=8 while preserving v1 lastGoodPdf
	markdownV2 := strings.Replace(markdownV1, "materials/chart.png", "deleted_chart.png", 1)
	v2, err := store.saveWorkspaceDocument(ctx, project.ProjectID, v1.Path, v1.SHA256, markdownV2)
	if err != nil {
		t.Fatal(err)
	}
	v2Route := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + v2.VersionID + "/latex"
	cReq2 := httptest.NewRequestWithContext(ctx, http.MethodPost, v2Route, strings.NewReader(`{"preset":"zh_article","compilePdf":true}`))
	cReq2.Header.Set("Content-Type", "application/json")
	cRec2 := httptest.NewRecorder()
	handler.ServeHTTP(cRec2, cReq2)
	if cRec2.Code != http.StatusOK {
		t.Fatalf("v2 compile returned %d: %s", cRec2.Code, cRec2.Body)
	}
	var resp2 latexExportResponse
	if err := json.Unmarshal(cRec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.Compiled {
		t.Fatalf("expected v2 compile with missing image to fail, got compiled=true")
	}
	foundExactLine := false
	for _, d := range resp2.Diagnostics {
		if d.SourceLine == 8 && strings.Contains(d.Message, "deleted_chart.png") {
			foundExactLine = true
			break
		}
	}
	if !foundExactLine {
		t.Fatalf("expected missing image diagnostic at sourceLine=8, got: %+v", resp2.Diagnostics)
	}
	if resp2.LastGoodPDF == nil || resp2.LastGoodPDF.ArtifactID != resp1.ArtifactID || resp2.LastGoodPDF.PdfSHA256 != resp1.PdfSHA256 {
		t.Fatalf("expected v1 immutable lastGoodPdf to be preserved, got: %+v", resp2.LastGoodPDF)
	}
}

func TestLatexCompileReportsBibTeXFailure(t *testing.T) {
	for _, tc := range []struct {
		name, windows, unix, want string
	}{
		{"missing", "", "", "未找到 BibTeX"},
		{"nonzero exit despite bibliography output", "echo partial>main.bbl\r\nexit /b 2", "echo partial > main.bbl\nexit 2", "BibTeX 处理参考文献失败"},
		{"zero exit without bibliography output", "exit /b 0", "exit 0", "BibTeX 未生成可用的参考文献"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := createLatexStubScript(t, "fake-xelatex",
				"echo \\citation{some-key}>main.aux\r\necho %%PDF-1.4 incomplete>main.pdf",
				"printf '%s\\n' '\\citation{some-key}' > main.aux\nprintf '%%PDF-1.4 incomplete' > main.pdf",
			)
			t.Setenv("PATH", filepath.Dir(stub))
			if tc.windows != "" {
				bibName, body := "bibtex", "#!/bin/sh\n"+tc.unix+"\n"
				if runtime.GOOS == "windows" {
					bibName, body = "bibtex.cmd", "@echo off\r\n"+tc.windows+"\r\n"
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(stub), bibName), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			pdf, diags, err := compileLatexSource(t.Context(), stub, `\cite{some-key}`, "@misc{some-key, title={A title}}", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(pdf) != 0 || len(diags) == 0 || !strings.Contains(diags[len(diags)-1].Message, tc.want) {
				t.Fatalf("expected %q and no PDF, got err=%v, pdf=%q, diagnostics=%+v", tc.want, err, pdf, diags)
			}
		})
	}
}

func TestLatexImmutablePDFReceiptsAndBackupRestore(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "req-latex-a5",
		Title:      "不可变 PDF 成品与备份恢复项目",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}

	v1, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "paper/receipt.md", "", "# 第一版\n\n## 引言\n内容一。\n")
	if err != nil {
		t.Fatal(err)
	}
	stubV1 := createLatexStubScript(t, "fake-xelatex-v1",
		"echo %%PDF-1.4 artifact-v1-bytes>main.pdf\r\nexit /b 0",
		"printf '%%PDF-1.4 artifact-v1-bytes' > main.pdf\nexit 0",
	)
	v1Route := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + v1.VersionID + "/latex"
	req1 := httptest.NewRequestWithContext(ctx, http.MethodPost, v1Route, strings.NewReader(`{"preset":"zh_article","compilePdf":true}`))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	NewHandler(store, nil, HandlerConfig{LatexBin: stubV1}).ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("v1 compile failed: %d %s", rec1.Code, rec1.Body)
	}
	var resp1 latexExportResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if !resp1.Compiled || resp1.ArtifactID == "" || !strings.Contains(resp1.PdfURL, "/files/latex-pdfs/"+resp1.ArtifactID) {
		t.Fatalf("expected immutable artifactId and pdfUrl for v1, got: %+v", resp1)
	}

	// Compile v2 with different PDF bytes
	v2, err := store.saveWorkspaceDocument(ctx, project.ProjectID, v1.Path, v1.SHA256, "# 第二版\n\n## 引言\n内容二。\n")
	if err != nil {
		t.Fatal(err)
	}
	stubV2 := createLatexStubScript(t, "fake-xelatex-v2",
		"echo %%PDF-1.4 artifact-v2-newer-bytes>main.pdf\r\nexit /b 0",
		"printf '%%PDF-1.4 artifact-v2-newer-bytes' > main.pdf\nexit 0",
	)
	v2Route := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + v2.VersionID + "/latex"
	req2 := httptest.NewRequestWithContext(ctx, http.MethodPost, v2Route, strings.NewReader(`{"preset":"zh_article","compilePdf":true}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	h2 := NewHandler(store, nil, HandlerConfig{LatexBin: stubV2})
	h2.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("v2 compile failed: %d %s", rec2.Code, rec2.Body)
	}
	var resp2 latexExportResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if !resp2.Compiled || resp2.ArtifactID == "" || resp2.ArtifactID == resp1.ArtifactID || resp2.PdfSHA256 == resp1.PdfSHA256 {
		t.Fatalf("expected distinct immutable artifact for v2, got v1=%+v v2=%+v", resp1, resp2)
	}

	// Dual-tab immutability: tab holding v1's pdfUrl STILL downloads v1's exact bytes & SHA-256!
	tab1Req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+resp1.PdfURL, nil)
	tab1Rec := httptest.NewRecorder()
	h2.ServeHTTP(tab1Rec, tab1Req)
	if tab1Rec.Code != http.StatusOK ||
		tab1Rec.Header().Get("X-Artifact-ID") != resp1.ArtifactID ||
		tab1Rec.Header().Get("X-Source-Version-ID") != v1.VersionID ||
		tab1Rec.Header().Get("X-PDF-SHA256") != resp1.PdfSHA256 ||
		!strings.HasPrefix(tab1Rec.Body.String(), "%PDF-1.4 artifact-v1-bytes") {
		t.Fatalf("v1 immutable pdfUrl drifted after v2 compile: code=%d headers=%v body=%q", tab1Rec.Code, tab1Rec.Header(), tab1Rec.Body.String())
	}

	// Convenience alias ?path=... returns latest (v2)
	latestReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+projectsPath+"/"+project.ProjectID+"/files/latex-pdf?path=paper/receipt.md", nil)
	latestRec := httptest.NewRecorder()
	h2.ServeHTTP(latestRec, latestReq)
	if latestRec.Code != http.StatusOK || latestRec.Header().Get("X-Artifact-ID") != resp2.ArtifactID || latestRec.Header().Get("X-PDF-SHA256") != resp2.PdfSHA256 {
		t.Fatalf("latest alias did not return v2: code=%d headers=%v", latestRec.Code, latestRec.Header())
	}

	// Backup & restore into a new directory with compiler DISABLED (LatexBin: "")
	backupPath := filepath.Join(t.TempDir(), "workspace-backup.zip")
	backupFile, err := os.Create(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.writeWorkspaceBackup(ctx, t.TempDir(), backupFile); err != nil {
		_ = backupFile.Close()
		t.Fatal(err)
	}
	if err := backupFile.Close(); err != nil {
		t.Fatal(err)
	}

	restoredDir := filepath.Join(t.TempDir(), "restored-workspace")
	if err := RestoreWorkspace(ctx, backupPath, restoredDir); err != nil {
		t.Fatalf("RestoreWorkspace failed: %v", err)
	}
	restoredStore, err := Open(restoredDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restoredStore.Close() })

	// Compiler is disabled (LatexBin: ""), yet historical v1 & v2 PDFs MUST still download identically!
	restoredHandler := NewHandler(restoredStore, nil, HandlerConfig{LatexBin: ""})
	for _, want := range []struct {
		name   string
		resp   latexExportResponse
		prefix string
	}{
		{"v1", resp1, "%PDF-1.4 artifact-v1-bytes"},
		{"v2", resp2, "%PDF-1.4 artifact-v2-newer-bytes"},
	} {
		dlReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+want.resp.PdfURL, nil)
		dlRec := httptest.NewRecorder()
		restoredHandler.ServeHTTP(dlRec, dlReq)
		if dlRec.Code != http.StatusOK ||
			dlRec.Header().Get("X-Artifact-ID") != want.resp.ArtifactID ||
			dlRec.Header().Get("X-PDF-SHA256") != want.resp.PdfSHA256 ||
			!strings.HasPrefix(dlRec.Body.String(), want.prefix) {
			t.Fatalf("restored download %s failed: code=%d headers=%v body=%q", want.name, dlRec.Code, dlRec.Header(), dlRec.Body.String())
		}
	}
}

func TestLatexSchemaMigrationV68ToV69(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, workspaceDatabase)
	if err := os.MkdirAll(filepath.Join(dir, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", workspaceSQLiteURI(dbPath, "_pragma=foreign_keys(ON)&_pragma=journal_mode(WAL)"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if err := migrate(db, 68); err != nil {
		_ = db.Close()
		t.Fatalf("migrate to 68 failed: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(dir)
	if err != nil {
		t.Fatalf("Open(dir) after v68 failed: %v", err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })

	var version int
	if err := upgraded.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != workspaceSchemaVersion || version < 69 {
		t.Fatalf("expected upgraded schema version >= 69 (%d), got %d", workspaceSchemaVersion, version)
	}
	var tableName string
	if err := upgraded.db.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name='latex_pdf_artifacts'`).Scan(&tableName); err != nil {
		t.Fatalf("latex_pdf_artifacts table missing after migration: %v", err)
	}

	// Verify ON DELETE CASCADE removes latex_pdf_artifacts when project is deleted
	project, _, err := upgraded.createProject(ctx, createProjectInput{
		RequestID:  "req-mig-69",
		Title:      "迁移级联删除测试",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := upgraded.saveWorkspaceDocument(ctx, project.ProjectID, "paper/mig.md", "", "# 标题\n\n## 引言\n测试。\n")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := upgraded.saveLatexLastGoodPDF(ctx, project.ProjectID, doc.WorkspaceFile, latexPresetZhArticle, []byte("%PDF-1.4 mig-test"))
	if err != nil {
		t.Fatal(err)
	}
	if err := upgraded.deleteProject(ctx, project.ProjectID, deleteProjectInput{
		ExpectedRevision: project.Revision,
		ConfirmTitle:     project.Title,
	}); err != nil {
		t.Fatalf("deleteProject failed with latex_pdf_artifacts present: %v", err)
	}
	var remaining int
	if err := upgraded.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM latex_pdf_artifacts WHERE artifact_id = ?`, saved.ArtifactID).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("expected latex_pdf_artifacts to cascade delete, got %d remaining", remaining)
	}
}

func TestLatexRealXeLaTeXDeliveryWithImageCiteTOC(t *testing.T) {
	xelatexBin := strings.TrimSpace(os.Getenv("RESEARCH_LATEX_BIN"))
	if xelatexBin == "" {
		candidate := `D:\deepseekharness\research-agent\.local\tinytex_dist\TinyTeX\bin\windows\xelatex.exe`
		if _, err := os.Stat(candidate); err == nil {
			xelatexBin = candidate
		}
	}
	if xelatexBin == "" {
		t.Skip("real xelatex.exe not available")
	}

	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "req-real-xelatex",
		Title:      "真实 XeLaTeX 交付实测",
		TemplateID: "paper",
	})
	if err != nil {
		t.Fatal(err)
	}

	pngBytes := makeTestPNGBytes(t, 40, 160, 90)
	if _, _, err := store.saveMaterial(ctx, project.ProjectID, "experiment_plot.png", bytes.NewReader(pngBytes)); err != nil {
		t.Fatal(err)
	}
	work := literature.Work{
		DOI:     "10.1000/realxetex.2026",
		Title:   "Reproducible LaTeX Compilation",
		Authors: []string{"Wang, Lin"},
		Journal: "Transactions on Research",
		Year:    2026,
	}
	if _, _, err := store.saveCitation(ctx, project.ProjectID, work); err != nil {
		t.Fatal(err)
	}
	citeKey := citationKey(work.DOI)

	enDoc, err := store.saveWorkspaceDocument(ctx, project.ProjectID, "paper/en_full.md", "", strings.Join([]string{
		"# Reproducible Research Delivery",
		"",
		"## Abstract",
		"We evaluate inline math $E = mc^2$ and bibliography citations [@" + citeKey + "].",
		"",
		"## Introduction",
		"Figure 1 shows the experimental plot.",
		"![Experimental Plot](experiment_plot.png)",
		"",
		"## Results",
		"$$",
		"\\sum_{i=1}^{n} x_i = S",
		"$$",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(store, nil, HandlerConfig{LatexBin: xelatexBin})
	enRoute := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + enDoc.VersionID + "/latex"
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, enRoute, strings.NewReader(`{"preset":"en_conference","compilePdf":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("real xelatex en_conference returned %d: %s", rec.Code, rec.Body)
	}
	var resp latexExportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Compiled || resp.PdfSize < 1024 || resp.ArtifactID == "" || resp.PdfURL == "" || resp.LastGoodPDF == nil || len(resp.Diagnostics) != 0 {
		t.Fatalf("real xelatex en_conference failed: compiled=%v err=%q diags=%+v size=%d", resp.Compiled, resp.CompileError, resp.Diagnostics, resp.PdfSize)
	}
	pdfData, err := base64.StdEncoding.DecodeString(resp.PdfBase64)
	if err != nil || len(pdfData) != resp.PdfSize || len(resp.Assets) != 1 ||
		!bytes.HasPrefix(pdfData, []byte("%PDF-")) || !bytes.HasSuffix(bytes.TrimSpace(pdfData), []byte("%%EOF")) {
		t.Fatalf("invalid output from real xelatex: err=%v len=%d assets=%+v", err, len(pdfData), resp.Assets)
	}
	t.Logf("real XeLaTeX en_conference succeeded: artifactId=%s pdfSize=%d sha256=%s assets=%d", resp.ArtifactID, resp.PdfSize, resp.PdfSHA256[:12], len(resp.Assets))

	baseSHA := enDoc.SHA256
	for _, tc := range []struct {
		name, from, to, diagnostic string
		sourceLine                 int
	}{
		{"missing explicit image", "experiment_plot.png", "other/experiment_plot.png", "other/experiment_plot.png", 8},
		{"unresolved citation", "[@" + citeKey + "]", "[@" + citeKey + "; @unknown-reference]", "BibTeX", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			brokenDoc, err := store.saveWorkspaceDocument(ctx, project.ProjectID, enDoc.Path, baseSHA, strings.Replace(enDoc.Content, tc.from, tc.to, 1))
			if err != nil {
				t.Fatal(err)
			}
			baseSHA = brokenDoc.SHA256
			brokenRoute := "http://127.0.0.1" + projectsPath + "/" + project.ProjectID + "/files/versions/" + brokenDoc.VersionID + "/latex"
			bReq := httptest.NewRequestWithContext(ctx, http.MethodPost, brokenRoute, strings.NewReader(`{"preset":"en_conference","compilePdf":true}`))
			bReq.Header.Set("Content-Type", "application/json")
			bRec := httptest.NewRecorder()
			handler.ServeHTTP(bRec, bReq)
			var broken latexExportResponse
			if err := json.Unmarshal(bRec.Body.Bytes(), &broken); err != nil || bRec.Code != http.StatusOK {
				t.Fatalf("broken compile returned %d: %s (decode error %v)", bRec.Code, bRec.Body, err)
			}
			if broken.Compiled || broken.ArtifactID != "" || broken.PdfBase64 != "" || broken.CompileError == "" ||
				broken.LastGoodPDF == nil || *broken.LastGoodPDF != *resp.LastGoodPDF {
				t.Fatalf("expected failed compile to preserve original receipt, got compiled=%v artifact=%q error=%q lastGood=%+v", broken.Compiled, broken.ArtifactID, broken.CompileError, broken.LastGoodPDF)
			}
			for _, d := range broken.Diagnostics {
				if strings.Contains(d.Message, tc.diagnostic) && (tc.sourceLine == 0 || d.SourceLine == tc.sourceLine) {
					return
				}
			}
			t.Fatalf("missing %q diagnostic at source line %d: %+v", tc.diagnostic, tc.sourceLine, broken.Diagnostics)
		})
	}

	download := httptest.NewRecorder()
	handler.ServeHTTP(download, httptest.NewRequestWithContext(ctx, http.MethodGet,
		"http://127.0.0.1"+projectsPath+"/"+project.ProjectID+"/files/latex-pdf?path="+enDoc.Path, nil))
	if download.Code != http.StatusOK || download.Header().Get("X-Artifact-ID") != resp.ArtifactID ||
		download.Header().Get("X-PDF-SHA256") != resp.PdfSHA256 || !bytes.Equal(download.Body.Bytes(), pdfData) {
		t.Fatalf("latest PDF download changed after failed compiles: status=%d headers=%v", download.Code, download.Header())
	}
}
