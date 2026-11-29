package workbench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	docxPagesCacheDir     = "docx-pages-cache"
	docxRenderTimeout     = 60 * time.Second
	maxDocxRenderedPDFCap = 64 << 20
)

var (
	pdfPageObjectPattern = regexp.MustCompile(`/Type\s*/Page\b`)
	pdfPagesCountPattern = regexp.MustCompile(`/Count\s+(\d+)`)
)

type docxPagesRecord struct {
	SourceSHA256 string `json:"sourceSha256"`
	PageCount    int    `json:"pageCount"`
	Renderer     string `json:"renderer"`
	PdfSHA256    string `json:"pdfSha256"`
	PdfSize      int    `json:"pdfSize"`
	CreatedAt    string `json:"createdAt"`
}

type docxPagesResponse struct {
	MaterialID   string `json:"materialId"`
	SourceSHA256 string `json:"sourceSha256"`
	PageCount    int    `json:"pageCount"`
	Renderer     string `json:"renderer"`
	PdfSHA256    string `json:"pdfSha256"`
	PdfSize      int    `json:"pdfSize"`
	PdfURL       string `json:"pdfUrl"`
	Cached       bool   `json:"cached"`
}

func (s *Store) registerDocxPagination(mux *http.ServeMux, docxRenderer string) {
	base := projectsPath + "/{id}/materials/{materialId}/docx-pages"
	mux.HandleFunc("POST "+base, s.handleRenderDocxPages(docxRenderer))
	mux.HandleFunc(base, methodNotAllowed("POST"))
	mux.HandleFunc("GET "+base+"/pdf", s.handleServeDocxPagesPDF(docxRenderer))
	mux.HandleFunc(base+"/pdf", methodNotAllowed("GET, HEAD"))
}

func detectDocxRendererMode(renderer string) string {
	trimmed := strings.TrimSpace(renderer)
	if trimmed == "" {
		return ""
	}
	if strings.EqualFold(trimmed, "wps-com") {
		return "wps-com"
	}
	base := strings.ToLower(filepath.Base(trimmed))
	baseNoExt := strings.TrimSuffix(base, filepath.Ext(base))
	if baseNoExt == "soffice" || baseNoExt == "libreoffice" {
		return "libreoffice"
	}
	return "custom"
}

func resolveDocxRenderer(renderer string) (mode, identity, resolved string, err error) {
	mode = detectDocxRendererMode(renderer)
	if mode == "" {
		return "", "", "", errors.New("DOCX renderer is not configured")
	}
	if mode == "wps-com" {
		return mode, "wps-com", "wps-com", nil
	}
	resolved, err = exec.LookPath(strings.TrimSpace(renderer))
	if err != nil {
		return mode, "", "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		return mode, "", "", errors.New("DOCX renderer is not an executable file")
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%d", mode, resolved, info.Size(), info.ModTime().UnixNano())))
	return mode, mode + "-" + hex.EncodeToString(sum[:8]), resolved, nil
}

func docxPagesCacheKey(sourceSHA256, rendererIdentity string) string {
	sum := sha256.Sum256([]byte("docx-pages-v1|" + sourceSHA256 + "|" + rendererIdentity))
	return hex.EncodeToString(sum[:])
}

func (s *Store) docxPagesDir() string {
	return filepath.Join(filepath.Dir(s.objectsDir), docxPagesCacheDir)
}

func (s *Store) loadCachedDocxPages(cacheKey, expectedSourceSHA256 string) (docxPagesRecord, string, bool) {
	if !validObjectDigest(cacheKey) {
		return docxPagesRecord{}, "", false
	}
	dir := s.docxPagesDir()
	metaRaw, err := os.ReadFile(filepath.Join(dir, cacheKey+".json"))
	if err != nil {
		return docxPagesRecord{}, "", false
	}
	var rec docxPagesRecord
	if err := json.Unmarshal(metaRaw, &rec); err != nil {
		return docxPagesRecord{}, "", false
	}
	if rec.SourceSHA256 != expectedSourceSHA256 || rec.PageCount <= 0 || !validObjectDigest(rec.PdfSHA256) {
		return docxPagesRecord{}, "", false
	}
	pdfPath := filepath.Join(dir, cacheKey+".pdf")
	pdfBytes, err := os.ReadFile(pdfPath)
	if err != nil || len(pdfBytes) != rec.PdfSize || !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		return docxPagesRecord{}, "", false
	}
	if fmt.Sprintf("%x", sha256.Sum256(pdfBytes)) != rec.PdfSHA256 {
		return docxPagesRecord{}, "", false
	}
	return rec, pdfPath, true
}

func (s *Store) saveCachedDocxPages(cacheKey string, rec docxPagesRecord, pdfBytes []byte) error {
	dir := s.docxPagesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	metaRaw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	pdfTmp := filepath.Join(dir, "."+cacheKey+".pdf.tmp")
	if err := os.WriteFile(pdfTmp, pdfBytes, 0o600); err != nil {
		return err
	}
	if err := os.Rename(pdfTmp, filepath.Join(dir, cacheKey+".pdf")); err != nil {
		_ = os.Remove(pdfTmp)
		return err
	}
	metaTmp := filepath.Join(dir, "."+cacheKey+".json.tmp")
	if err := os.WriteFile(metaTmp, metaRaw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(metaTmp, filepath.Join(dir, cacheKey+".json")); err != nil {
		_ = os.Remove(metaTmp)
		return err
	}
	return nil
}

// countPDFPages counts real PDF pages in pure Go by parsing /Type /Page objects
// (with fallback to /Count for compressed PDF 1.5+ object streams).
func countPDFPages(pdfBytes []byte) (int, error) {
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		return 0, errors.New("渲染结果不是有效的 PDF 文件。")
	}
	matches := pdfPageObjectPattern.FindAllIndex(pdfBytes, -1)
	if len(matches) > 0 {
		return len(matches), nil
	}
	maxCount := 0
	for _, m := range pdfPagesCountPattern.FindAllSubmatch(pdfBytes, -1) {
		if n, err := strconv.Atoi(string(m[1])); err == nil && n > maxCount {
			maxCount = n
		}
	}
	if maxCount > 0 {
		return maxCount, nil
	}
	return 0, errors.New("生成的 PDF 未检测到有效页面。")
}

func renderDocxToPDF(ctx context.Context, mode, resolved string, docxBytes []byte) ([]byte, error) {
	renderCtx, cancel := context.WithTimeout(ctx, docxRenderTimeout)
	defer cancel()

	tmpDir, err := os.MkdirTemp("", "research-docx-pages-*")
	if err != nil {
		return nil, errors.New("无法创建真分页渲染临时目录。")
	}
	defer os.RemoveAll(tmpDir)

	inputPath := filepath.Join(tmpDir, "input.docx")
	outputPath := filepath.Join(tmpDir, "output.pdf")
	if err := os.WriteFile(inputPath, docxBytes, 0o600); err != nil {
		return nil, errors.New("无法写入待渲染的 DOCX 临时副本。")
	}

	var cmd *exec.Cmd
	var expectedPDF string
	switch mode {
	case "libreoffice":
		cmd = exec.CommandContext(renderCtx, resolved, "--headless", "--convert-to", "pdf", "--outdir", tmpDir, inputPath)
		expectedPDF = filepath.Join(tmpDir, "input.pdf")
	case "wps-com":
		if runtime.GOOS != "windows" {
			return nil, errors.New("wps-com 真分页渲染仅支持 Windows 环境。")
		}
		psScript := `$ErrorActionPreference = 'Stop'
$app = $null
$doc = $null
try {
    try { $app = New-Object -ComObject KWPS.Application } catch { $app = New-Object -ComObject Word.Application }
    $app.Visible = $false
    $doc = $app.Documents.Open($env:RESEARCH_DOCX_IN, $false, $true)
    $doc.ExportAsFixedFormat($env:RESEARCH_DOCX_OUT, 17)
} finally {
    if ($doc -ne $null) { try { $doc.Close($false) } catch {} }
    if ($app -ne $null) { try { $app.Quit() } catch {} }
}`
		cmd = exec.CommandContext(renderCtx, "powershell", "-NoProfile", "-NonInteractive", "-Command", psScript)
		cmd.Env = append(os.Environ(),
			"RESEARCH_DOCX_IN="+inputPath,
			"RESEARCH_DOCX_OUT="+outputPath,
		)
		expectedPDF = outputPath
	default:
		cmd = exec.CommandContext(renderCtx, resolved, inputPath, outputPath)
		expectedPDF = outputPath
	}
	cmd.Dir = tmpDir
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	runErr := cmd.Run()
	if errors.Is(renderCtx.Err(), context.DeadlineExceeded) {
		return nil, errors.New("DOCX 真分页渲染超时（超过 60 秒）。")
	}
	if runErr != nil {
		return nil, errors.New("DOCX 真分页渲染器执行失败，请检查配置与文件完整性。")
	}
	pdfBytes, err := os.ReadFile(expectedPDF)
	if err != nil || len(pdfBytes) == 0 {
		return nil, errors.New("DOCX 真分页渲染器未输出有效的 PDF 文件。")
	}
	if len(pdfBytes) > maxDocxRenderedPDFCap {
		return nil, errors.New("生成的真分页 PDF 超出大小限制（64 MiB）。")
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		return nil, errors.New("DOCX 真分页渲染器输出的文件不是有效的 PDF。")
	}
	return pdfBytes, nil
}

func isDocxMaterial(material Material) bool {
	if material.Format == "word" {
		return true
	}
	ext := strings.ToLower(path.Ext(material.Name))
	return ext == ".docx" || ext == ".dotx"
}

func (s *Store) handleRenderDocxPages(docxRenderer string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, projectID, materialID := r.Context(), r.PathValue("id"), r.PathValue("materialId")
		material, err := s.getMaterial(ctx, projectID, materialID)
		if err != nil {
			writeMaterialError(w, "read material for docx pagination", err)
			return
		}
		if !isDocxMaterial(material) {
			writeError(w, http.StatusUnprocessableEntity, "FORMAT_UNSUPPORTED", "真分页渲染仅支持 Word（.docx）资料。")
			return
		}
		if strings.TrimSpace(docxRenderer) == "" {
			writeError(w, http.StatusServiceUnavailable, "CAPABILITY_MISSING",
				"未配置 RESEARCH_DOCX_RENDERER，无法执行 DOCX 真分页渲染。当前仍可使用正文和表格节选预览。")
			return
		}
		mode, identity, resolved, err := resolveDocxRenderer(docxRenderer)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "CAPABILITY_UNAVAILABLE",
				"无法找到或访问配置的 DOCX 真分页渲染器，请检查本机环境配置。")
			return
		}
		pdfURL := fmt.Sprintf("%s/%s/materials/%s/docx-pages/pdf",
			projectsPath, url.PathEscape(projectID), url.PathEscape(materialID))
		cacheKey := docxPagesCacheKey(material.SHA256, identity)

		s.docxPagesMu.Lock()
		cachedRec, _, hit := s.loadCachedDocxPages(cacheKey, material.SHA256)
		s.docxPagesMu.Unlock()
		if hit {
			writeJSON(w, http.StatusOK, docxPagesResponse{
				MaterialID:   material.MaterialID,
				SourceSHA256: material.SHA256,
				PageCount:    cachedRec.PageCount,
				Renderer:     cachedRec.Renderer,
				PdfSHA256:    cachedRec.PdfSHA256,
				PdfSize:      cachedRec.PdfSize,
				PdfURL:       pdfURL,
				Cached:       true,
			})
			return
		}

		docxBytes, err := s.readObject(material.SHA256)
		if err != nil {
			writeStoreError(w, "read DOCX object for pagination", err)
			return
		}
		pdfBytes, err := renderDocxToPDF(ctx, mode, resolved, docxBytes)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, "DOCX_RENDER_FAILED", err.Error())
			return
		}
		pages, err := countPDFPages(pdfBytes)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, "DOCX_RENDER_FAILED", err.Error())
			return
		}
		rec := docxPagesRecord{
			SourceSHA256: material.SHA256,
			PageCount:    pages,
			Renderer:     mode,
			PdfSHA256:    fmt.Sprintf("%x", sha256.Sum256(pdfBytes)),
			PdfSize:      len(pdfBytes),
			CreatedAt:    time.Now().UTC().Format(createdAtLayout),
		}
		s.docxPagesMu.Lock()
		saveErr := s.saveCachedDocxPages(cacheKey, rec, pdfBytes)
		s.docxPagesMu.Unlock()
		if saveErr != nil {
			writeStoreError(w, "save docx pages cache", saveErr)
			return
		}
		writeJSON(w, http.StatusOK, docxPagesResponse{
			MaterialID:   material.MaterialID,
			SourceSHA256: material.SHA256,
			PageCount:    rec.PageCount,
			Renderer:     rec.Renderer,
			PdfSHA256:    rec.PdfSHA256,
			PdfSize:      rec.PdfSize,
			PdfURL:       pdfURL,
			Cached:       false,
		})
	}
}

func (s *Store) handleServeDocxPagesPDF(docxRenderer string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, projectID, materialID := r.Context(), r.PathValue("id"), r.PathValue("materialId")
		material, err := s.getMaterial(ctx, projectID, materialID)
		if err != nil {
			writeMaterialError(w, "read material for docx pages pdf", err)
			return
		}
		if !isDocxMaterial(material) {
			writeError(w, http.StatusUnprocessableEntity, "FORMAT_UNSUPPORTED", "真分页 PDF 仅支持 Word（.docx）资料。")
			return
		}
		expectedSource := strings.TrimSpace(r.Header.Get("X-Source-SHA256"))
		if expectedSource == "" {
			expectedSource = strings.TrimSpace(r.URL.Query().Get("sourceSha256"))
		}
		if expectedSource != "" && !strings.EqualFold(expectedSource, material.SHA256) {
			writeError(w, http.StatusConflict, "SOURCE_MISMATCH", "请求的原文件 SHA-256 与当前资料版本不一致。")
			return
		}
		if strings.TrimSpace(docxRenderer) == "" {
			writeError(w, http.StatusServiceUnavailable, "CAPABILITY_MISSING", "未配置 RESEARCH_DOCX_RENDERER，无法读取真分页 PDF。")
			return
		}
		_, identity, _, err := resolveDocxRenderer(docxRenderer)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "CAPABILITY_UNAVAILABLE", "配置的 DOCX 真分页渲染器不可用。")
			return
		}
		cacheKey := docxPagesCacheKey(material.SHA256, identity)

		s.docxPagesMu.Lock()
		rec, pdfPath, hit := s.loadCachedDocxPages(cacheKey, material.SHA256)
		s.docxPagesMu.Unlock()
		if !hit {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "尚未生成该 DOCX 的真分页缓存，请先触发真分页渲染。")
			return
		}
		file, err := os.Open(pdfPath)
		if err != nil {
			writeStoreError(w, "open cached docx pages pdf", err)
			return
		}
		defer file.Close()

		pdfName := strings.TrimSuffix(material.Name, path.Ext(material.Name)) + ".pdf"
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Source-SHA256", material.SHA256)
		w.Header().Set("X-PDF-SHA256", rec.PdfSHA256)
		w.Header().Set("X-Page-Count", strconv.Itoa(rec.PageCount))
		http.ServeContent(w, r, pdfName, time.Time{}, file)
	}
}
