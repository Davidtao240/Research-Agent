package workbench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildMinimalMultiPagePDF(pages int) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	kids := make([]string, 0, pages)
	for i := 0; i < pages; i++ {
		kids = append(kids, fmt.Sprintf("%d 0 R", 3+i))
	}
	fmt.Fprintf(&buf, "2 0 obj\n<< /Type /Pages /Count %d /Kids [ %s ] >>\nendobj\n", pages, strings.Join(kids, " "))
	for i := 0; i < pages; i++ {
		fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] >>\nendobj\n", 3+i)
	}
	buf.WriteString("trailer\n<< /Root 1 0 R >>\n%%EOF\n")
	return buf.Bytes()
}

func TestDocxPaginationCountPDFPages(t *testing.T) {
	for _, n := range []int{1, 3, 7} {
		pdf := buildMinimalMultiPagePDF(n)
		got, err := countPDFPages(pdf)
		if err != nil || got != n {
			t.Fatalf("countPDFPages(%d pages) = (%d, %v)", n, got, err)
		}
	}
	// Compressed object stream fallback using /Count
	compressed := []byte("%PDF-1.5\n1 0 obj\n<< /Type /Pages /Count 5 >>\nendobj\n%%EOF\n")
	if got, err := countPDFPages(compressed); err != nil || got != 5 {
		t.Fatalf("compressed countPDFPages = (%d, %v), want 5", got, err)
	}
	if _, err := countPDFPages([]byte("not a pdf")); err == nil {
		t.Fatal("expected error for non-PDF input")
	}
}

func TestDocxPaginationRenderCacheRangeAndIsolation(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	projectA, _, err := store.createProject(ctx, createProjectInput{RequestID: "docx-pg-a", Title: "DOCX 真分页项目 A", TemplateID: "paper"})
	if err != nil {
		t.Fatal(err)
	}
	projectB, _, err := store.createProject(ctx, createProjectInput{RequestID: "docx-pg-b", Title: "DOCX 隔离项目 B", TemplateID: "paper"})
	if err != nil {
		t.Fatal(err)
	}

	docxMat, _, err := store.saveMaterial(ctx, projectA.ProjectID, "manuscript.docx", bytes.NewReader([]byte("PK\x03\x04stub-docx-content")))
	if err != nil {
		t.Fatal(err)
	}
	txtMat, _, err := store.saveMaterial(ctx, projectA.ProjectID, "readme.txt", strings.NewReader("plain text"))
	if err != nil {
		t.Fatal(err)
	}

	baseRoute := "http://127.0.0.1" + projectsPath + "/" + projectA.ProjectID + "/materials/" + docxMat.MaterialID + "/docx-pages"

	// 1. Unconfigured renderer -> 503 CAPABILITY_MISSING
	t.Run("unconfigured returns 503", func(t *testing.T) {
		rec := httptest.NewRecorder()
		NewHandler(store, nil, HandlerConfig{}).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, baseRoute, nil))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "CAPABILITY_MISSING") {
			t.Fatalf("expected 503 CAPABILITY_MISSING, got %d: %s", rec.Code, rec.Body)
		}
	})

	// 2. Non-docx material -> 422 FORMAT_UNSUPPORTED
	t.Run("non-docx returns 422", func(t *testing.T) {
		txtRoute := "http://127.0.0.1" + projectsPath + "/" + projectA.ProjectID + "/materials/" + txtMat.MaterialID + "/docx-pages"
		rec := httptest.NewRecorder()
		NewHandler(store, nil, HandlerConfig{}).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, txtRoute, nil))
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "FORMAT_UNSUPPORTED") {
			t.Fatalf("expected 422 FORMAT_UNSUPPORTED, got %d: %s", rec.Code, rec.Body)
		}
	})

	// 3. Custom stub renderer generates valid 3-page PDF, caches on repeat, supports Range & X-Source-SHA256, and enforces project isolation
	t.Run("custom renderer counts pages caches and serves range pdf", func(t *testing.T) {
		fixtureDir := t.TempDir()
		samplePDF := buildMinimalMultiPagePDF(3)
		fixturePDF := filepath.Join(fixtureDir, "sample-3p.pdf")
		if err := os.WriteFile(fixturePDF, samplePDF, 0o600); err != nil {
			t.Fatal(err)
		}
		callsFile := filepath.Join(fixtureDir, "calls.log")
		stub := createLatexStubScript(t, "custom-docx-renderer",
			fmt.Sprintf("if \"%%~1\"==\"--version\" (\r\n  echo CustomDocxRenderer 1.2.3\r\n  exit /b 0\r\n)\r\necho hit>>%q\r\ncopy /Y %q \"%%~2\" >nul\r\nexit /b 0", callsFile, fixturePDF),
			fmt.Sprintf("if [ \"$1\" = \"--version\" ]; then echo 'CustomDocxRenderer 1.2.3'; exit 0; fi\necho hit >> %q\ncp %q \"$2\"\nexit 0", callsFile, fixturePDF),
		)

		handler := NewHandler(store, nil, HandlerConfig{DocxRenderer: stub})

		// First render: miss -> cached=false
		rec1 := httptest.NewRecorder()
		handler.ServeHTTP(rec1, httptest.NewRequestWithContext(ctx, http.MethodPost, baseRoute, nil))
		if rec1.Code != http.StatusOK {
			t.Fatalf("first render returned %d: %s", rec1.Code, rec1.Body)
		}
		var resp1 docxPagesResponse
		if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
			t.Fatal(err)
		}
		wantPdfSHA := fmt.Sprintf("%x", sha256.Sum256(samplePDF))
		if resp1.MaterialID != docxMat.MaterialID || resp1.SourceSHA256 != docxMat.SHA256 ||
			resp1.PageCount != 3 || resp1.Renderer != "custom" || resp1.Cached ||
			resp1.PdfSHA256 != wantPdfSHA || resp1.PdfSize != len(samplePDF) || resp1.PdfURL == "" {
			t.Fatalf("unexpected first render response: %+v", resp1)
		}

		// Second render: cache hit -> cached=true, stub NOT invoked again
		rec2 := httptest.NewRecorder()
		handler.ServeHTTP(rec2, httptest.NewRequestWithContext(ctx, http.MethodPost, baseRoute, nil))
		if rec2.Code != http.StatusOK {
			t.Fatalf("second render returned %d: %s", rec2.Code, rec2.Body)
		}
		var resp2 docxPagesResponse
		if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
			t.Fatal(err)
		}
		if !resp2.Cached || resp2.PageCount != 3 || resp2.PdfSHA256 != wantPdfSHA {
			t.Fatalf("expected cached hit response, got: %+v", resp2)
		}
		callLog, err := os.ReadFile(callsFile)
		if err != nil {
			t.Fatal(err)
		}
		if lines := strings.Split(strings.TrimSpace(string(callLog)), "\n"); len(lines) != 1 {
			t.Fatalf("expected renderer called once, got %d calls (%q)", len(lines), string(callLog))
		}

		// GET PDF full content + headers
		pdfReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+resp1.PdfURL, nil)
		pdfReq.Header.Set("X-Source-SHA256", docxMat.SHA256)
		pdfRec := httptest.NewRecorder()
		handler.ServeHTTP(pdfRec, pdfReq)
		if pdfRec.Code != http.StatusOK || pdfRec.Header().Get("Content-Type") != "application/pdf" ||
			pdfRec.Header().Get("X-Source-SHA256") != docxMat.SHA256 || pdfRec.Header().Get("X-PDF-SHA256") != wantPdfSHA ||
			pdfRec.Header().Get("X-Page-Count") != "3" || !bytes.Equal(pdfRec.Body.Bytes(), samplePDF) {
			t.Fatalf("PDF download mismatch: code=%d headers=%v len=%d", pdfRec.Code, pdfRec.Header(), pdfRec.Body.Len())
		}

		// GET PDF with Range header -> 206 Partial Content
		rangeReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+resp1.PdfURL, nil)
		rangeReq.Header.Set("Range", "bytes=0-7")
		rangeRec := httptest.NewRecorder()
		handler.ServeHTTP(rangeRec, rangeReq)
		if rangeRec.Code != http.StatusPartialContent || rangeRec.Body.String() != "%PDF-1.4" {
			t.Fatalf("Range read returned %d body=%q", rangeRec.Code, rangeRec.Body.String())
		}

		// Wrong X-Source-SHA256 -> 409 SOURCE_MISMATCH
		mismatchReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+resp1.PdfURL, nil)
		mismatchReq.Header.Set("X-Source-SHA256", strings.Repeat("0", 64))
		mismatchRec := httptest.NewRecorder()
		handler.ServeHTTP(mismatchRec, mismatchReq)
		if mismatchRec.Code != http.StatusConflict || !strings.Contains(mismatchRec.Body.String(), "SOURCE_MISMATCH") {
			t.Fatalf("expected 409 SOURCE_MISMATCH, got %d: %s", mismatchRec.Code, mismatchRec.Body)
		}

		// Cross-project isolation -> 404 for both POST and GET
		otherPost := "http://127.0.0.1" + projectsPath + "/" + projectB.ProjectID + "/materials/" + docxMat.MaterialID + "/docx-pages"
		isoPost := httptest.NewRecorder()
		handler.ServeHTTP(isoPost, httptest.NewRequestWithContext(ctx, http.MethodPost, otherPost, nil))
		if isoPost.Code != http.StatusNotFound {
			t.Fatalf("cross-project POST returned %d, want 404", isoPost.Code)
		}
		isoGet := httptest.NewRecorder()
		handler.ServeHTTP(isoGet, httptest.NewRequestWithContext(ctx, http.MethodGet, otherPost+"/pdf", nil))
		if isoGet.Code != http.StatusNotFound {
			t.Fatalf("cross-project GET returned %d, want 404", isoGet.Code)
		}
	})

	// 4. LibreOffice soffice mode argument verification
	t.Run("soffice mode passes headless convert-to pdf flags", func(t *testing.T) {
		fixtureDir := t.TempDir()
		samplePDF := buildMinimalMultiPagePDF(2)
		fixturePDF := filepath.Join(fixtureDir, "sample-2p.pdf")
		if err := os.WriteFile(fixturePDF, samplePDF, 0o600); err != nil {
			t.Fatal(err)
		}
		var sofficeStub string
		if runtime.GOOS == "windows" {
			sofficeStub = filepath.Join(fixtureDir, "soffice.cmd")
			script := fmt.Sprintf("@echo off\r\necho %%* | findstr /C:\"--headless\" >nul || exit /b 2\r\necho %%* | findstr /C:\"--convert-to\" >nul || exit /b 3\r\ncopy /Y %q \"%%~5\\input.pdf\" >nul\r\nexit /b 0\r\n", fixturePDF)
			if err := os.WriteFile(sofficeStub, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		} else {
			sofficeStub = filepath.Join(fixtureDir, "soffice")
			script := fmt.Sprintf("#!/bin/sh\necho \"$*\" | grep -q -- '--headless' || exit 2\ncp %q \"$5/input.pdf\"\nexit 0\n", fixturePDF)
			if err := os.WriteFile(sofficeStub, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		rec := httptest.NewRecorder()
		NewHandler(store, nil, HandlerConfig{DocxRenderer: sofficeStub}).ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, baseRoute, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("soffice render returned %d: %s", rec.Code, rec.Body)
		}
		var resp docxPagesResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Renderer != "libreoffice" || resp.PageCount != 2 {
			t.Fatalf("unexpected soffice response: %+v", resp)
		}
	})
}

func TestDocxRenderedPageQuoteInTurnReferences(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID:  "docx-page-quote-proj",
		Title:      "DOCX 真分页按页引用验证",
		TemplateID: "freeform",
	})
	if err != nil {
		t.Fatal(err)
	}
	mat, _, err := store.saveMaterial(ctx, project.ProjectID, "report.docx", strings.NewReader("PK\x03\x04fake-docx-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	renderedDigest := strings.Repeat("c", 64)

	quotes := map[string]pdfQuote{
		mat.MaterialID: {
			SHA256:            mat.SHA256,
			Page:              3,
			Text:              "第三页实验结论摘录",
			RenderedPDFSHA256: renderedDigest,
		},
	}
	if !validTurnReferences([]string{mat.MaterialID}, quotes) {
		t.Fatalf("expected DOCX rendered page quote to pass validTurnReferences")
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	refs, err := resolveTurnReferences(ctx, tx, project.ProjectID, []string{mat.MaterialID}, quotes)
	if err != nil {
		t.Fatalf("resolveTurnReferences rejected DOCX page quote: %v", err)
	}
	if len(refs) != 1 || refs[0].Format != "word" || refs[0].Page != 3 ||
		refs[0].Quote != "第三页实验结论摘录" || refs[0].RenderedPDFSHA256 != renderedDigest {
		t.Fatalf("unexpected resolved DOCX page reference: %+v", refs)
	}

	// Mismatched DOCX version digest must be rejected.
	badQuotes := map[string]pdfQuote{
		mat.MaterialID: {
			SHA256:            strings.Repeat("d", 64),
			Page:              3,
			Text:              "第三页实验结论摘录",
			RenderedPDFSHA256: renderedDigest,
		},
	}
	if _, err := resolveTurnReferences(ctx, tx, project.ProjectID, []string{mat.MaterialID}, badQuotes); !errors.Is(err, errInvalidTurnReference) {
		t.Fatalf("expected errInvalidTurnReference on mismatched DOCX SHA-256, got %v", err)
	}
}
