package workbench

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const latexPDFArtifactsSchema = `
	CREATE TABLE latex_pdf_artifacts (
		artifact_id TEXT NOT NULL PRIMARY KEY,
		project_id TEXT NOT NULL REFERENCES projects(project_id) ON DELETE CASCADE,
		source_version_id TEXT NOT NULL,
		source_path TEXT NOT NULL,
		source_sha256 TEXT NOT NULL,
		preset TEXT NOT NULL,
		pdf_filename TEXT NOT NULL,
		pdf_sha256 TEXT NOT NULL,
		pdf_size INTEGER NOT NULL,
		created_at TEXT NOT NULL
	);
	CREATE INDEX latex_pdf_artifacts_latest ON latex_pdf_artifacts(project_id, source_path, created_at DESC);
	PRAGMA user_version = 69;
`

const latexCompileTimeout = 60 * time.Second

const (
	latexPresetZhArticle       = "zh_article"
	latexPresetEnConference    = "en_conference"
	latexPresetZhThesis        = "zh_thesis"
	latexPresetModelingContest = "modeling_contest"
)

type latexDiagnostic struct {
	Line       int    `json:"line"`
	SourceLine int    `json:"sourceLine,omitempty"`
	Message    string `json:"message"`
}

type latexExportRequest struct {
	Preset     string `json:"preset"`
	CompilePDF bool   `json:"compilePdf"`
}

type latexExportAsset struct {
	OriginalRef string `json:"originalRef"`
	ZipPath     string `json:"zipPath"`
	SourceKind  string `json:"sourceKind"`
	SourceID    string `json:"sourceId"`
	SHA256      string `json:"sha256"`
	Size        int    `json:"size"`
}

type latexBundledAsset struct {
	latexExportAsset
	Data []byte
}

type latexLastGoodPDF struct {
	ArtifactID   string `json:"artifactId"`
	VersionID    string `json:"versionId"`
	SourcePath   string `json:"sourcePath"`
	SourceSHA256 string `json:"sourceSha256"`
	Preset       string `json:"preset"`
	PdfFilename  string `json:"pdfFilename"`
	PdfSHA256    string `json:"pdfSha256"`
	PdfSize      int    `json:"pdfSize"`
	PdfURL       string `json:"pdfUrl"`
	CompiledAt   string `json:"compiledAt"`
}

type latexExportResponse struct {
	VersionID    string             `json:"versionId"`
	SourcePath   string             `json:"sourcePath"`
	SourceSHA256 string             `json:"sourceSha256"`
	Preset       string             `json:"preset"`
	TexFilename  string             `json:"texFilename"`
	TexContent   string             `json:"texContent"`
	BibContent   string             `json:"bibContent"`
	TexSHA256    string             `json:"texSha256"`
	Assets       []latexExportAsset `json:"assets,omitempty"`
	Compiled     bool               `json:"compiled"`
	ArtifactID   string             `json:"artifactId,omitempty"`
	PdfFilename  string             `json:"pdfFilename,omitempty"`
	PdfSHA256    string             `json:"pdfSha256,omitempty"`
	PdfSize      int                `json:"pdfSize,omitempty"`
	PdfURL       string             `json:"pdfUrl,omitempty"`
	PdfBase64    string             `json:"pdfBase64,omitempty"`
	CompileError string             `json:"compileError,omitempty"`
	Diagnostics  []latexDiagnostic  `json:"diagnostics,omitempty"`
	LastGoodPDF  *latexLastGoodPDF  `json:"lastGoodPdf,omitempty"`
}

var (
	latexTableSepPattern    = regexp.MustCompile(`^\|?(?:\s*:?-{2,}:?\s*\|)+\s*:?-{2,}:?\s*\|?$`)
	latexOrderedListPattern = regexp.MustCompile(`^\d+\.\s+(.+)$`)
	latexImagePattern       = regexp.MustCompile(`^!\[([^\]]*)\]\(([^)]+)\)$`)
	latexErrLinePattern     = regexp.MustCompile(`^l\.(\d+)\b(.*)$`)
	latexFileLineErrPattern = regexp.MustCompile(`^[^:\r\n]+\.tex:(\d+):\s*(.+)$`)
	latexWarnLinePattern    = regexp.MustCompile(`(?:LaTeX|Package\s+\S+)\s+Warning:\s*(.+?)\s+on input line (\d+)\.?`)
	latexCitationWarning    = regexp.MustCompile(`(?m)^LaTeX Warning: (?:Citation |There were undefined citations\.)`)
	latexTextEscapes        = strings.NewReplacer(
		`\`, `\textbackslash{}`,
		`{`, `\{`,
		`}`, `\}`,
		`%`, `\%`,
		`&`, `\&`,
		`#`, `\#`,
		`_`, `\_`,
		`^`, `\textasciicircum{}`,
		`~`, `\textasciitilde{}`,
	)
)

func normalizeLatexPreset(preset string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "", latexPresetZhArticle:
		return latexPresetZhArticle, true
	case latexPresetEnConference:
		return latexPresetEnConference, true
	case latexPresetZhThesis:
		return latexPresetZhThesis, true
	case latexPresetModelingContest:
		return latexPresetModelingContest, true
	default:
		return "", false
	}
}

func texFilenameFor(workspacePath string) string {
	base := path.Base(workspacePath)
	return strings.TrimSuffix(base, path.Ext(base)) + ".tex"
}

func pdfFilenameFor(workspacePath string) string {
	base := path.Base(workspacePath)
	return strings.TrimSuffix(base, path.Ext(base)) + ".pdf"
}

func (s *Store) registerLatex(mux *http.ServeMux, latexBin string) {
	route := projectsPath + "/{id}/files/versions/{versionId}/latex"
	mux.HandleFunc("POST "+route, s.handleLatexExport(latexBin, false))
	mux.HandleFunc(route, methodNotAllowed("POST"))
	zipRoute := route + "/zip"
	mux.HandleFunc("POST "+zipRoute, s.handleLatexExport(latexBin, true))
	mux.HandleFunc(zipRoute, methodNotAllowed("POST"))
	artifactRoute := projectsPath + "/{id}/files/latex-pdfs/{artifactId}"
	mux.HandleFunc("GET "+artifactRoute, s.handleLatexPDFArtifact)
	mux.HandleFunc(artifactRoute, methodNotAllowed("GET, HEAD"))
	lastGoodRoute := projectsPath + "/{id}/files/latex-pdf"
	mux.HandleFunc("GET "+lastGoodRoute, s.handleLatexLastGoodPDF)
	mux.HandleFunc(lastGoodRoute, methodNotAllowed("GET, HEAD"))
}

func latexArtifactPDFURL(projectID, artifactID string) string {
	return fmt.Sprintf("%s/%s/files/latex-pdfs/%s",
		projectsPath, url.PathEscape(projectID), url.PathEscape(artifactID))
}

func (s *Store) saveLatexLastGoodPDF(ctx context.Context, projectID string, file WorkspaceFile, preset string, pdfBytes []byte) (latexLastGoodPDF, error) {
	if len(pdfBytes) == 0 {
		return latexLastGoodPDF{}, errors.New("compiled PDF is empty")
	}
	pdfSHA := fmt.Sprintf("%x", sha256.Sum256(pdfBytes))
	if err := s.saveObjectBytes(pdfSHA, pdfBytes); err != nil {
		return latexLastGoodPDF{}, fmt.Errorf("publish compiled PDF object: %w", err)
	}
	artifactID := rand.Text()
	pdfFilename := pdfFilenameFor(file.Path)
	createdAt := time.Now().UTC().Format(createdAtLayout)
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO latex_pdf_artifacts (
			artifact_id, project_id, source_version_id, source_path, source_sha256,
			preset, pdf_filename, pdf_sha256, pdf_size, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, artifactID, projectID, file.VersionID, file.Path, file.SHA256,
		preset, pdfFilename, pdfSHA, len(pdfBytes), createdAt); err != nil {
		return latexLastGoodPDF{}, fmt.Errorf("record compiled PDF artifact: %w", err)
	}
	return latexLastGoodPDF{
		ArtifactID:   artifactID,
		VersionID:    file.VersionID,
		SourcePath:   file.Path,
		SourceSHA256: file.SHA256,
		Preset:       preset,
		PdfFilename:  pdfFilename,
		PdfSHA256:    pdfSHA,
		PdfSize:      len(pdfBytes),
		PdfURL:       latexArtifactPDFURL(projectID, artifactID),
		CompiledAt:   createdAt,
	}, nil
}

func scanLatexPDFArtifact(row interface{ Scan(...any) error }, projectID string) (latexLastGoodPDF, error) {
	var rec latexLastGoodPDF
	err := row.Scan(
		&rec.ArtifactID, &rec.VersionID, &rec.SourcePath, &rec.SourceSHA256,
		&rec.Preset, &rec.PdfFilename, &rec.PdfSHA256, &rec.PdfSize, &rec.CompiledAt,
	)
	if err != nil {
		return latexLastGoodPDF{}, err
	}
	rec.PdfURL = latexArtifactPDFURL(projectID, rec.ArtifactID)
	return rec, nil
}

func (s *Store) readVerifiedLatexPDF(rec latexLastGoodPDF) ([]byte, error) {
	if !validObjectDigest(rec.PdfSHA256) || rec.PdfSize <= 0 {
		return nil, errors.New("invalid latex PDF artifact metadata")
	}
	pdfBytes, err := s.readObject(rec.PdfSHA256)
	if err != nil {
		return nil, err
	}
	if len(pdfBytes) != rec.PdfSize || fmt.Sprintf("%x", sha256.Sum256(pdfBytes)) != rec.PdfSHA256 {
		return nil, errors.New("stored latex PDF object digest mismatch")
	}
	return pdfBytes, nil
}

func (s *Store) loadLatexPDFArtifact(ctx context.Context, projectID, artifactID string) (latexLastGoodPDF, []byte, error) {
	rec, err := scanLatexPDFArtifact(s.db.QueryRowContext(ctx, `
		SELECT artifact_id, source_version_id, source_path, source_sha256,
		       preset, pdf_filename, pdf_sha256, pdf_size, created_at
		FROM latex_pdf_artifacts
		WHERE project_id = ? AND artifact_id = ?
	`, projectID, artifactID), projectID)
	if err != nil {
		return latexLastGoodPDF{}, nil, err
	}
	pdfBytes, err := s.readVerifiedLatexPDF(rec)
	if err != nil {
		return latexLastGoodPDF{}, nil, err
	}
	return rec, pdfBytes, nil
}

func (s *Store) loadLatexLastGoodPDF(ctx context.Context, projectID, filePath string) (latexLastGoodPDF, []byte, bool) {
	rec, err := scanLatexPDFArtifact(s.db.QueryRowContext(ctx, `
		SELECT artifact_id, source_version_id, source_path, source_sha256,
		       preset, pdf_filename, pdf_sha256, pdf_size, created_at
		FROM latex_pdf_artifacts
		WHERE project_id = ? AND source_path = ?
		ORDER BY created_at DESC, rowid DESC
		LIMIT 1
	`, projectID, filePath), projectID)
	if err != nil {
		return latexLastGoodPDF{}, nil, false
	}
	pdfBytes, err := s.readVerifiedLatexPDF(rec)
	if err != nil {
		return latexLastGoodPDF{}, nil, false
	}
	return rec, pdfBytes, true
}

func serveLatexPDFArtifact(w http.ResponseWriter, r *http.Request, artifact latexLastGoodPDF, pdfBytes []byte) {
	expectedPDFSHA := strings.TrimSpace(r.Header.Get("X-PDF-SHA256"))
	if expectedPDFSHA == "" {
		expectedPDFSHA = strings.TrimSpace(r.URL.Query().Get("sha256"))
	}
	if expectedPDFSHA != "" && !strings.EqualFold(expectedPDFSHA, artifact.PdfSHA256) {
		writeError(w, http.StatusConflict, "PDF_MISMATCH", "请求的 PDF 摘要与当前保留的成功编译成品不一致。")
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": artifact.PdfFilename}))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Artifact-ID", artifact.ArtifactID)
	w.Header().Set("X-Source-Version-ID", artifact.VersionID)
	w.Header().Set("X-Source-SHA256", artifact.SourceSHA256)
	w.Header().Set("X-PDF-SHA256", artifact.PdfSHA256)
	w.Header().Set("Content-Length", strconv.Itoa(len(pdfBytes)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(pdfBytes)
	}
}

func (s *Store) handleLatexPDFArtifact(w http.ResponseWriter, r *http.Request) {
	ctx, projectID, artifactID := r.Context(), r.PathValue("id"), strings.TrimSpace(r.PathValue("artifactId"))
	if _, err := s.getProject(ctx, projectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "项目不存在。")
			return
		}
		writeStoreError(w, "read project for latex pdf artifact", err)
		return
	}
	if artifactID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提供有效的 PDF 成品编号。")
		return
	}
	artifact, pdfBytes, err := s.loadLatexPDFArtifact(ctx, projectID, artifactID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "未找到对应的不可变 PDF 成品。")
			return
		}
		writeStoreError(w, "read immutable latex pdf artifact", err)
		return
	}
	serveLatexPDFArtifact(w, r, artifact, pdfBytes)
}

func (s *Store) handleLatexLastGoodPDF(w http.ResponseWriter, r *http.Request) {
	ctx, projectID := r.Context(), r.PathValue("id")
	if _, err := s.getProject(ctx, projectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "项目不存在。")
			return
		}
		writeStoreError(w, "read project for latex pdf", err)
		return
	}
	filePath := strings.TrimSpace(r.URL.Query().Get("path"))
	if !validWorkspacePath(filePath) {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提供有效的工作区稿件路径。")
		return
	}
	lastGood, pdfBytes, ok := s.loadLatexLastGoodPDF(ctx, projectID, filePath)
	if !ok {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "当前稿件尚无成功编译的 PDF 成品。")
		return
	}
	serveLatexPDFArtifact(w, r, lastGood, pdfBytes)
}

func (s *Store) handleLatexExport(latexBin string, asZip bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input latexExportRequest
		if r.ContentLength != 0 {
			if !readJSON(w, r, &input, 4<<10) {
				return
			}
		}
		preset, ok := normalizeLatexPreset(input.Preset)
		if !ok {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "版式预设须为 zh_article、en_conference、zh_thesis 或 modeling_contest。")
			return
		}
		ctx, projectID, versionID := r.Context(), r.PathValue("id"), r.PathValue("versionId")
		file, err := s.workspaceVersion(ctx, projectID, versionID)
		if err != nil {
			writeWorkspaceError(w, "read LaTeX export source", err)
			return
		}
		switch strings.ToLower(path.Ext(file.Path)) {
		case ".md", ".markdown":
		default:
			writeError(w, http.StatusUnprocessableEntity, "FORMAT_UNSUPPORTED", "LaTeX 导出仅支持已保存的 Markdown 稿件。")
			return
		}
		doc, err := s.readWorkspaceDocument(file)
		if err != nil {
			writeStoreError(w, "read Markdown for LaTeX export", err)
			return
		}
		if strings.TrimSpace(doc.Content) == "" {
			writeError(w, http.StatusUnprocessableEntity, "EMPTY_DOCUMENT", "请先保存稿件正文。")
			return
		}
		citations, err := s.listCitations(ctx, projectID, 0, -1)
		if err != nil {
			writeStoreError(w, "read citations for LaTeX export", err)
			return
		}
		resolver, err := s.newLatexAssetResolver(ctx, projectID, doc.Path)
		if err != nil {
			writeStoreError(w, "load project assets for LaTeX export", err)
			return
		}
		bibContent := bibliography(citations)
		texContent, lineMap, bundledAssets, assetDiags := renderMarkdownToLatex(doc, preset, bibContent, resolver)
		texName := texFilenameFor(file.Path)
		texDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(texContent)))

		if asZip {
			zipBytes, err := buildLatexZip(texName, texContent, bibContent, bundledAssets)
			if err != nil {
				writeStoreError(w, "build LaTeX ZIP", err)
				return
			}
			zipName := strings.TrimSuffix(texName, ".tex") + "-latex.zip"
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": zipName}))
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Source-SHA256", file.SHA256)
			w.Header().Set("X-Tex-SHA256", texDigest)
			w.Header().Set("Content-Length", strconv.Itoa(len(zipBytes)))
			_, _ = w.Write(zipBytes)
			return
		}

		exportAssets := make([]latexExportAsset, 0, len(bundledAssets))
		for _, a := range bundledAssets {
			exportAssets = append(exportAssets, a.latexExportAsset)
		}

		resp := latexExportResponse{
			VersionID:    file.VersionID,
			SourcePath:   file.Path,
			SourceSHA256: file.SHA256,
			Preset:       preset,
			TexFilename:  texName,
			TexContent:   texContent,
			BibContent:   bibContent,
			TexSHA256:    texDigest,
			Assets:       exportAssets,
		}

		if !input.CompilePDF {
			if len(assetDiags) > 0 {
				resp.Diagnostics = assetDiags
			}
			if lastGood, _, ok := s.loadLatexLastGoodPDF(ctx, projectID, file.Path); ok {
				resp.LastGoodPDF = &lastGood
			}
			writeJSON(w, http.StatusOK, resp)
			return
		}

		if latexBin == "" {
			writeError(w, http.StatusServiceUnavailable, "CAPABILITY_MISSING",
				"未配置 RESEARCH_LATEX_BIN，无法执行本地 PDF 编译。当前仍可预览、保存或下载 .tex 源码。")
			return
		}

		var pdfBytes []byte
		var compileErr error
		if len(assetDiags) > 0 {
			resp.Diagnostics = assetDiags
			compileErr = fmt.Errorf("稿件引用了 %d 个未找到或不支持的图片资源，已中止 PDF 编译。", len(assetDiags))
		} else {
			compileCtx, cancel := context.WithTimeout(ctx, latexCompileTimeout)
			defer cancel()
			pdfBytes, resp.Diagnostics, compileErr = compileLatexSource(compileCtx, latexBin, texContent, bibContent, bundledAssets)
			for i := range resp.Diagnostics {
				d := &resp.Diagnostics[i]
				if d.Line >= 1 && d.Line <= len(lineMap) && lineMap[d.Line-1] > 0 {
					d.SourceLine = lineMap[d.Line-1]
				}
			}
		}
		if compileErr != nil {
			resp.Compiled = false
			resp.CompileError = compileErr.Error()
			if lastGood, _, ok := s.loadLatexLastGoodPDF(ctx, projectID, file.Path); ok {
				resp.LastGoodPDF = &lastGood
			}
			writeJSON(w, http.StatusOK, resp)
			return
		}
		savedGood, err := s.saveLatexLastGoodPDF(ctx, projectID, file, preset, pdfBytes)
		if err != nil {
			writeStoreError(w, "save compiled LaTeX PDF artifact", err)
			return
		}
		resp.Compiled = true
		resp.ArtifactID = savedGood.ArtifactID
		resp.PdfFilename = savedGood.PdfFilename
		resp.PdfSHA256 = savedGood.PdfSHA256
		resp.PdfSize = savedGood.PdfSize
		resp.PdfURL = savedGood.PdfURL
		resp.PdfBase64 = base64.StdEncoding.EncodeToString(pdfBytes)
		resp.LastGoodPDF = &savedGood
		writeJSON(w, http.StatusOK, resp)
	}
}

type latexAssetResolver struct {
	store     *Store
	docDir    string
	materials []Material
	files     []WorkspaceFile
	byKey     map[string]latexBundledAsset
	assets    []latexBundledAsset
}

func (s *Store) newLatexAssetResolver(ctx context.Context, projectID, docPath string) (*latexAssetResolver, error) {
	materials, err := s.queryMaterials(ctx, `SELECT `+materialColumns+` FROM materials WHERE project_id = ? ORDER BY ordinal DESC`, projectID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+workspaceFileColumns+` FROM workspace_versions
		WHERE project_id = ? AND ordinal IN (
			SELECT MAX(ordinal) FROM workspace_versions WHERE project_id = ? GROUP BY path
		) ORDER BY ordinal DESC`, projectID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []WorkspaceFile
	for rows.Next() {
		f, err := scanWorkspaceFile(rows)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &latexAssetResolver{
		store:     s,
		docDir:    path.Dir(docPath),
		materials: materials,
		files:     files,
		byKey:     make(map[string]latexBundledAsset),
	}, nil
}

func parseMarkdownImageTarget(raw string) string {
	target := strings.TrimSpace(raw)
	if strings.HasPrefix(target, "<") {
		if end := strings.IndexByte(target, '>'); end > 1 {
			return strings.TrimSpace(target[1:end])
		}
	}
	// Strip optional Markdown title: path.png "title" or path.png 'title'
	for _, sep := range []string{` "`, ` '`} {
		if idx := strings.Index(target, sep); idx > 0 {
			target = strings.TrimSpace(target[:idx])
		}
	}
	return target
}

func latexSupportedImageExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".png", ".jpg", ".jpeg", ".pdf":
		return true
	default:
		return false
	}
}

func sanitizeLatexAssetFilename(index int, rawName, ext string) string {
	base := strings.TrimSuffix(path.Base(strings.ReplaceAll(rawName, `\`, "/")), path.Ext(rawName))
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '.':
			b.WriteByte('-')
		}
		if b.Len() >= 36 {
			break
		}
	}
	clean := strings.Trim(b.String(), "-_")
	if clean == "" {
		clean = "asset"
	}
	return fmt.Sprintf("figures/fig-%02d-%s%s", index, clean, strings.ToLower(ext))
}

func (r *latexAssetResolver) resolve(rawSrc string) (latexBundledAsset, string, bool) {
	if r == nil {
		return latexBundledAsset{}, fmt.Sprintf("引用的图片资源 %q 未在项目资料或工作区中找到。", rawSrc), false
	}
	target := parseMarkdownImageTarget(rawSrc)
	if target == "" {
		return latexBundledAsset{}, "图片引用路径为空。", false
	}
	lowerTarget := strings.ToLower(target)
	if strings.HasPrefix(lowerTarget, "http://") || strings.HasPrefix(lowerTarget, "https://") || strings.HasPrefix(lowerTarget, "data:") {
		return latexBundledAsset{}, fmt.Sprintf("不支持在离线 LaTeX 构建中引用外部地址 %q，请先上传至项目资料或保存到工作区。", target), false
	}
	norm := strings.ReplaceAll(target, `\`, "/")
	materialID, byMaterialID := strings.CutPrefix(norm, "material:")
	materialName, byMaterialName := strings.CutPrefix(norm, "materials/")
	bareName := !byMaterialID && !strings.Contains(norm, "/")

	var (
		sourceKind string
		sourceID   string
		origName   string
		digest     string
		found      bool
	)

	// Material selectors are exact. Bare names retain the legacy lookup order.
	if byMaterialID || bareName {
		for _, m := range r.materials {
			if m.MaterialID == materialID {
				sourceKind, sourceID, origName, digest, found = "material", m.MaterialID, m.Name, m.SHA256, true
				break
			}
		}
	}
	if !found && (byMaterialName || bareName) {
		for _, m := range r.materials {
			if m.Name == materialName {
				sourceKind, sourceID, origName, digest, found = "material", m.MaterialID, m.Name, m.SHA256, true
				break
			}
		}
	}
	if !found && !byMaterialID {
		// Unqualified paths keep the workspace-root-first order; dot paths are document-relative.
		var candidates []string
		if !strings.HasPrefix(norm, "./") && !strings.HasPrefix(norm, "../") {
			candidates = append(candidates, path.Clean(strings.TrimPrefix(norm, "/")))
		}
		if !path.IsAbs(norm) {
			candidates = append(candidates, path.Join(r.docDir, norm))
		}
		for _, cand := range candidates {
			if !validWorkspacePath(cand) {
				continue
			}
			for _, f := range r.files {
				if f.Path == cand {
					sourceKind, sourceID, origName, digest, found = "workspace", f.VersionID, f.Path, f.SHA256, true
					break
				}
			}
			if found {
				break
			}
		}
	}
	// Only a bare name may fall back to a case-insensitive basename match.
	if !found && bareName {
		wantBase := strings.ToLower(path.Base(norm))
		for _, m := range r.materials {
			if strings.ToLower(path.Base(m.Name)) == wantBase {
				sourceKind, sourceID, origName, digest, found = "material", m.MaterialID, m.Name, m.SHA256, true
				break
			}
		}
		if !found {
			for _, f := range r.files {
				if strings.ToLower(path.Base(f.Path)) == wantBase {
					sourceKind, sourceID, origName, digest, found = "workspace", f.VersionID, f.Path, f.SHA256, true
					break
				}
			}
		}
	}

	if !found {
		return latexBundledAsset{}, fmt.Sprintf("引用的图片资源 %q 未在项目资料或工作区中找到。", target), false
	}

	ext := strings.ToLower(path.Ext(origName))
	if !latexSupportedImageExt(ext) {
		return latexBundledAsset{}, fmt.Sprintf("图片资源 %q（匹配 %q）格式 %q 不受 XeLaTeX 直接支持，请转换为 PNG/JPG/PDF。", target, origName, ext), false
	}

	cacheKey := digest + ":" + ext
	if existing, ok := r.byKey[cacheKey]; ok {
		return existing, "", true
	}

	data, err := r.store.readObject(digest)
	if err != nil {
		return latexBundledAsset{}, fmt.Sprintf("无法读取图片资源 %q 的对象内容。", origName), false
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return latexBundledAsset{}, fmt.Sprintf("图片资源 %q 的对象摘要校验失败。", origName), false
	}

	zipPath := sanitizeLatexAssetFilename(len(r.assets)+1, origName, ext)
	bundled := latexBundledAsset{
		latexExportAsset: latexExportAsset{
			OriginalRef: target,
			ZipPath:     zipPath,
			SourceKind:  sourceKind,
			SourceID:    sourceID,
			SHA256:      digest,
			Size:        len(data),
		},
		Data: data,
	}
	r.byKey[cacheKey] = bundled
	r.assets = append(r.assets, bundled)
	return bundled, "", true
}

func buildLatexZip(texName, texContent, bibContent string, assets []latexBundledAsset) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	addBytes := func(name string, data []byte) error {
		header := &zip.FileHeader{
			Name:     name,
			Method:   zip.Deflate,
			Modified: time.Unix(0, 0).UTC(),
		}
		writer, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		_, err = writer.Write(data)
		return err
	}
	if err := addBytes(texName, []byte(texContent)); err != nil {
		return nil, err
	}
	if strings.TrimSpace(bibContent) != "" {
		if err := addBytes("references.bib", []byte(bibContent)); err != nil {
			return nil, err
		}
	}
	for _, asset := range assets {
		if err := addBytes(asset.ZipPath, asset.Data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func findCompanionBibtexBin(latexBin string) string {
	if compiler, err := exec.LookPath(latexBin); err == nil {
		if dir, err := filepath.Abs(filepath.Dir(compiler)); err == nil {
			if bibtex, err := exec.LookPath(filepath.Join(dir, "bibtex")); err == nil {
				return bibtex
			}
		}
	}
	bibtex, err := exec.LookPath("bibtex")
	if err != nil {
		return ""
	}
	return bibtex
}

func compileLatexSource(ctx context.Context, latexBin, texContent, bibContent string, assets []latexBundledAsset) ([]byte, []latexDiagnostic, error) {
	tmpDir, err := os.MkdirTemp("", "research-latex-*")
	if err != nil {
		return nil, nil, fmt.Errorf("无法创建临时编译目录。")
	}
	defer os.RemoveAll(tmpDir)

	texPath := filepath.Join(tmpDir, "main.tex")
	if err := os.WriteFile(texPath, []byte(texContent), 0o600); err != nil {
		return nil, nil, fmt.Errorf("无法写入临时 LaTeX 源码。")
	}
	if strings.TrimSpace(bibContent) != "" {
		if err := os.WriteFile(filepath.Join(tmpDir, "references.bib"), []byte(bibContent), 0o600); err != nil {
			return nil, nil, fmt.Errorf("无法写入临时参考文献库。")
		}
	}
	for _, asset := range assets {
		destPath := filepath.Join(tmpDir, filepath.FromSlash(asset.ZipPath))
		if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
			return nil, nil, fmt.Errorf("无法创建临时图件目录。")
		}
		if err := os.WriteFile(destPath, asset.Data, 0o600); err != nil {
			return nil, nil, fmt.Errorf("无法写入临时图件 %s。", asset.ZipPath)
		}
	}

	runTexPass := func() (string, error) {
		// 严格禁止 -shell-escape，强制传入 -no-shell-escape。
		cmd := exec.CommandContext(ctx, latexBin,
			"-interaction=nonstopmode",
			"-halt-on-error",
			"-no-shell-escape",
			"-output-directory", tmpDir,
			texPath,
		)
		cmd.Dir = tmpDir
		var combined bytes.Buffer
		cmd.Stdout = &combined
		cmd.Stderr = &combined
		runErr := cmd.Run()

		logText := combined.String()
		if fileLog, err := os.ReadFile(filepath.Join(tmpDir, "main.log")); err == nil && len(fileLog) > 0 {
			logText = logText + "\n" + string(fileLog)
		}
		return logText, runErr
	}

	// Pass 1: initial XeLaTeX compile
	logText, runErr := runTexPass()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, parseLatexLog(logText), fmt.Errorf("LaTeX 编译超时（超过 %d 秒），已中止且未修改原稿。", int(latexCompileTimeout.Seconds()))
	}
	if runErr != nil {
		diagnostics := parseLatexLog(logText)
		if len(diagnostics) == 0 {
			diagnostics = append(diagnostics, latexDiagnostic{
				Line:    1,
				Message: "编译器返回非零退出码，请检查 LaTeX 源码语法或本机宏包环境。",
			})
		}
		return nil, diagnostics, fmt.Errorf("LaTeX 编译失败，共解析到 %d 条诊断信息，已保存稿件未被覆盖。", len(diagnostics))
	}

	bibFailure := func(message string) ([]byte, []latexDiagnostic, error) {
		diagnostics := parseLatexLog(logText)
		line := 1
		for _, diagnostic := range diagnostics {
			if strings.HasPrefix(diagnostic.Message, "警告：Citation ") {
				line = diagnostic.Line
				break
			}
		}
		return nil, append(diagnostics, latexDiagnostic{Line: line, Message: message}), errors.New(message)
	}

	// XeLaTeX records active citations in its auxiliary file. A literal \cite in a listing is not a citation.
	aux, auxErr := os.ReadFile(filepath.Join(tmpDir, "main.aux"))
	hasCitations := bytes.HasPrefix(aux, []byte(`\citation{`)) || bytes.Contains(aux, []byte("\n\\citation{"))
	if !hasCitations && latexCitationWarning.MatchString(logText) {
		return bibFailure("BibTeX 无法处理引文：XeLaTeX 辅助文件缺少可用的引文记录。")
	}
	if hasCitations {
		if auxErr != nil || strings.TrimSpace(bibContent) == "" {
			return bibFailure("BibTeX 无法处理引文：缺少可用的辅助文件或参考文献库。")
		}
		bibtexBin := findCompanionBibtexBin(latexBin)
		if bibtexBin == "" {
			return bibFailure("未找到 BibTeX，请安装 BibTeX 并将其放在 XeLaTeX 同一目录或加入 PATH。")
		}
		bibCmd := exec.CommandContext(ctx, bibtexBin, "main")
		bibCmd.Dir = tmpDir
		if err := bibCmd.Run(); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return bibFailure("BibTeX 处理参考文献超时，已中止 PDF 编译。")
			}
			return bibFailure("BibTeX 处理参考文献失败，请检查文献条目及本机 BibTeX 安装。")
		}
		bbl, err := os.ReadFile(filepath.Join(tmpDir, "main.bbl"))
		if err != nil || len(bytes.TrimSpace(bbl)) == 0 {
			return bibFailure("BibTeX 未生成可用的参考文献，请检查文献条目和引用键。")
		}
	}

	hasTOC := strings.Contains(texContent, `\tableofcontents`)
	hasRef := strings.Contains(texContent, `\ref{`) || strings.Contains(texContent, `\pageref{`)
	// Bounded multi-pass to populate TOC, citations, and cross-references.
	if hasCitations || hasTOC || hasRef {
		logText, runErr = runTexPass()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, parseLatexLog(logText), fmt.Errorf("LaTeX 编译超时（超过 %d 秒），已中止且未修改原稿。", int(latexCompileTimeout.Seconds()))
		}
		if runErr == nil && (hasCitations || hasTOC) {
			logText, runErr = runTexPass()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, parseLatexLog(logText), fmt.Errorf("LaTeX 编译超时（超过 %d 秒），已中止且未修改原稿。", int(latexCompileTimeout.Seconds()))
			}
		}
	}

	if runErr == nil && latexCitationWarning.MatchString(logText) {
		return bibFailure("BibTeX 处理后仍有未解析的引文，请检查引用键是否存在于参考文献库。")
	}
	diagnostics := parseLatexLog(logText)
	pdfPath := filepath.Join(tmpDir, "main.pdf")
	pdfBytes, readErr := os.ReadFile(pdfPath)
	if runErr != nil || readErr != nil || len(pdfBytes) == 0 {
		if len(diagnostics) == 0 {
			diagnostics = append(diagnostics, latexDiagnostic{
				Line:    1,
				Message: "编译器返回非零退出码，请检查 LaTeX 源码语法或本机宏包环境。",
			})
		}
		return nil, diagnostics, fmt.Errorf("LaTeX 编译失败，共解析到 %d 条诊断信息，已保存稿件未被覆盖。", len(diagnostics))
	}
	return pdfBytes, diagnostics, nil
}

// parseLatexLog extracts structured line diagnostics from TeX compiler logs.
func parseLatexLog(logText string) []latexDiagnostic {
	lines := strings.Split(strings.ReplaceAll(logText, "\r\n", "\n"), "\n")
	var result []latexDiagnostic
	seen := map[string]bool{}
	add := func(line int, msg string) {
		msg = strings.TrimSpace(msg)
		if msg == "" || line <= 0 || len(result) >= 50 {
			return
		}
		key := fmt.Sprintf("%d:%s", line, msg)
		if seen[key] {
			return
		}
		seen[key] = true
		result = append(result, latexDiagnostic{Line: line, Message: msg})
	}

	pendingErr := ""
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "! ") {
			pendingErr = strings.TrimSpace(strings.TrimPrefix(line, "! "))
			continue
		}
		if pendingErr != "" {
			if m := latexErrLinePattern.FindStringSubmatch(line); m != nil {
				if num, err := strconv.Atoi(m[1]); err == nil {
					detail := strings.TrimSpace(m[2])
					if detail != "" {
						add(num, fmt.Sprintf("%s（%s）", pendingErr, detail))
					} else {
						add(num, pendingErr)
					}
					pendingErr = ""
					continue
				}
			}
		}
		if m := latexFileLineErrPattern.FindStringSubmatch(line); m != nil {
			if num, err := strconv.Atoi(m[1]); err == nil {
				add(num, m[2])
				continue
			}
		}
		if m := latexWarnLinePattern.FindStringSubmatch(line); m != nil {
			if num, err := strconv.Atoi(m[2]); err == nil {
				add(num, "警告："+m[1])
				continue
			}
		}
	}
	if pendingErr != "" && len(result) == 0 {
		add(1, pendingErr)
	}
	return result
}

func renderMarkdownToLatex(doc WorkspaceDocument, preset, bibContent string, resolver *latexAssetResolver) (string, []int, []latexBundledAsset, []latexDiagnostic) {
	type outLine struct {
		text    string
		srcLine int
	}
	var out []outLine
	var assetDiags []latexDiagnostic
	emit := func(srcLine int, text string) {
		for _, part := range strings.Split(text, "\n") {
			out = append(out, outLine{text: part, srcLine: srcLine})
		}
	}

	lines := strings.Split(strings.ReplaceAll(doc.Content, "\r\n", "\n"), "\n")
	title := strings.TrimSuffix(path.Base(doc.Path), path.Ext(doc.Path))
	titleLine := 1
	hasExplicitTOC := false
	sectionCount := 0
	{
		var scanFence byte
		var scanFenceLen int
		scanMath := false
		titleFound := false
		for idx, raw := range lines {
			trimmed := strings.TrimSpace(raw)
			if marker, length, rest, ok := fenceLine(trimmed); ok {
				if scanFenceLen == 0 {
					scanFence, scanFenceLen = marker, length
				} else if marker == scanFence && length >= scanFenceLen && strings.TrimSpace(rest) == "" {
					scanFence, scanFenceLen = 0, 0
				}
				continue
			}
			if scanFenceLen != 0 {
				continue
			}
			if scanMath {
				if trimmed == "$$" {
					scanMath = false
				}
				continue
			}
			if trimmed == "$$" {
				scanMath = true
				continue
			}
			if !titleFound && strings.HasPrefix(trimmed, "# ") {
				title = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
				titleLine = idx + 1
				titleFound = true
				continue
			}
			lowerTrim := strings.ToLower(trimmed)
			if lowerTrim == "[toc]" || lowerTrim == "[[_toc_]]" {
				hasExplicitTOC = true
				continue
			}
			if match := paperHeading.FindStringSubmatch(trimmed); match != nil {
				level := 0
				for level < len(trimmed) && trimmed[level] == '#' {
					level++
				}
				if level == 2 {
					h := strings.ToLower(strings.TrimSpace(match[1]))
					if h != "摘要" && h != "abstract" {
						sectionCount++
					}
				}
			}
		}
	}
	includeAutoTOC := !hasExplicitTOC && (preset == latexPresetZhThesis || preset == latexPresetModelingContest || sectionCount >= 2)

	emit(1, "% Research Workbench LaTeX Export")
	emit(1, fmt.Sprintf("%% Source-Path: %s", doc.Path))
	emit(1, fmt.Sprintf("%% Source-Version-ID: %s", doc.VersionID))
	emit(1, fmt.Sprintf("%% Source-SHA256: %s", doc.SHA256))
	emit(1, fmt.Sprintf("%% Preset: %s", preset))

	switch preset {
	case latexPresetEnConference:
		emit(1, `\documentclass[10pt,twocolumn,letterpaper]{article}`)
		emit(1, `\usepackage[margin=0.75in]{geometry}`)
		emit(1, `\usepackage{times}`)
	case latexPresetZhThesis:
		emit(1, `\documentclass[12pt,a4paper]{ctexrep}`)
		emit(1, `\usepackage[margin=2.5cm]{geometry}`)
		emit(1, `\usepackage{setspace}`)
		emit(1, `\onehalfspacing`)
	case latexPresetModelingContest:
		emit(1, `\documentclass[12pt,a4paper]{ctexart}`)
		emit(1, `\usepackage[margin=2.5cm]{geometry}`)
		emit(1, `\usepackage{float}`)
	default:
		emit(1, `\documentclass[11pt,a4paper]{ctexart}`)
		emit(1, `\usepackage[margin=2.5cm]{geometry}`)
	}
	emit(1, `\usepackage{amsmath,amssymb}`)
	emit(1, `\usepackage{booktabs}`)
	emit(1, `\usepackage{graphicx}`)
	emit(1, `\usepackage{listings}`)
	emit(1, `\usepackage{hyperref}`)
	emit(1, `\lstset{basicstyle=\ttfamily\small,breaklines=true,frame=single}`)
	emit(titleLine, fmt.Sprintf(`\title{%s}`, formatLatexInline(title)))
	emit(titleLine, `\author{}`)
	emit(titleLine, `\date{}`)
	emit(1, "")
	emit(1, `\begin{document}`)
	emit(titleLine, `\maketitle`)
	if includeAutoTOC {
		emit(titleLine, `\tableofcontents`)
	}
	emit(1, "")

	inAbstract := false
	closeAbstract := func(srcLine int) {
		if inAbstract {
			emit(srcLine, `\end{abstract}`)
			emit(srcLine, "")
			inAbstract = false
		}
	}

	inList := ""
	closeList := func(srcLine int) {
		if inList != "" {
			emit(srcLine, fmt.Sprintf(`\end{%s}`, inList))
			inList = ""
		}
	}

	var fenceMarker byte
	var fenceLen int
	inDisplayMath := false
	titleSkipped := false

	for i := 0; i < len(lines); i++ {
		srcLine := i + 1
		raw := lines[i]
		trimmed := strings.TrimSpace(raw)

		if marker, length, rest, ok := fenceLine(trimmed); ok {
			if fenceLen == 0 {
				closeList(srcLine)
				fenceMarker = marker
				fenceLen = length
				emit(srcLine, `\begin{lstlisting}`)
			} else if marker == fenceMarker && length >= fenceLen && strings.TrimSpace(rest) == "" {
				fenceMarker = 0
				fenceLen = 0
				emit(srcLine, `\end{lstlisting}`)
			} else {
				emit(srcLine, raw)
			}
			continue
		}
		if fenceLen != 0 {
			emit(srcLine, raw)
			continue
		}

		if inDisplayMath {
			if trimmed == "$$" {
				emit(srcLine, `\]`)
				inDisplayMath = false
			} else {
				emit(srcLine, raw)
			}
			continue
		}
		if trimmed == "$$" {
			closeList(srcLine)
			emit(srcLine, `\[`)
			inDisplayMath = true
			continue
		}
		if strings.HasPrefix(trimmed, "$$") && strings.HasSuffix(trimmed, "$$") && len(trimmed) > 4 {
			closeList(srcLine)
			expr := strings.TrimSpace(trimmed[2 : len(trimmed)-2])
			emit(srcLine, `\[ `+expr+` \]`)
			continue
		}

		if trimmed == "" {
			closeList(srcLine)
			emit(srcLine, "")
			continue
		}

		if !titleSkipped && strings.HasPrefix(trimmed, "# ") {
			titleSkipped = true
			continue
		}

		// Markdown table -> booktabs three-line table
		if strings.Contains(trimmed, "|") && i+1 < len(lines) && latexTableSepPattern.MatchString(strings.TrimSpace(lines[i+1])) {
			closeList(srcLine)
			headers := splitMarkdownTableRow(trimmed)
			var bodyRows [][]string
			j := i + 2
			for j < len(lines) {
				rowLine := strings.TrimSpace(lines[j])
				if rowLine == "" || !strings.Contains(rowLine, "|") {
					break
				}
				bodyRows = append(bodyRows, splitMarkdownTableRow(rowLine))
				j++
			}
			colSpec := strings.Repeat("l", max(1, len(headers)))
			emit(srcLine, `\begin{table}[htbp]`)
			emit(srcLine, `\centering`)
			emit(srcLine, fmt.Sprintf(`\begin{tabular}{%s}`, colSpec))
			emit(srcLine, `\toprule`)
			emit(srcLine, formatLatexTableRow(headers)+` \\`)
			emit(srcLine, `\midrule`)
			for rIdx, row := range bodyRows {
				for len(row) < len(headers) {
					row = append(row, "")
				}
				emit(i+3+rIdx, formatLatexTableRow(row[:len(headers)])+` \\`)
			}
			emit(srcLine, `\bottomrule`)
			emit(srcLine, `\end{tabular}`)
			emit(srcLine, `\end{table}`)
			emit(srcLine, "")
			i = j - 1
			continue
		}

		if match := paperHeading.FindStringSubmatch(trimmed); match != nil {
			closeList(srcLine)
			level := 0
			for level < len(trimmed) && trimmed[level] == '#' {
				level++
			}
			headingText := strings.TrimSpace(match[1])
			lowerHeading := strings.ToLower(headingText)
			if level == 2 && (lowerHeading == "摘要" || lowerHeading == "abstract") {
				closeAbstract(srcLine)
				emit(srcLine, `\begin{abstract}`)
				inAbstract = true
				continue
			}
			closeAbstract(srcLine)
			cmd := `\section`
			if preset == latexPresetZhThesis {
				switch level {
				case 2:
					cmd = `\chapter`
				case 3:
					cmd = `\section`
				case 4:
					cmd = `\subsection`
				default:
					cmd = `\subsubsection`
				}
			} else {
				switch level {
				case 2:
					cmd = `\section`
				case 3:
					cmd = `\subsection`
				default:
					cmd = `\subsubsection`
				}
			}
			emit(srcLine, fmt.Sprintf(`%s{%s}`, cmd, formatLatexInline(headingText)))
			continue
		}

		// Keywords line
		if strings.HasPrefix(trimmed, "关键词：") || strings.HasPrefix(trimmed, "关键词:") {
			closeList(srcLine)
			kw := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(trimmed, "关键词："), "关键词:"))
			emit(srcLine, fmt.Sprintf(`\noindent\textbf{关键词：}%s`, formatLatexInline(kw)))
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "keywords:") {
			closeList(srcLine)
			kw := strings.TrimSpace(trimmed[len("keywords:"):])
			emit(srcLine, fmt.Sprintf(`\noindent\textbf{Keywords: }%s`, formatLatexInline(kw)))
			continue
		}

		// Unordered list
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			if inList != "itemize" {
				closeList(srcLine)
				emit(srcLine, `\begin{itemize}`)
				inList = "itemize"
			}
			emit(srcLine, `  \item `+formatLatexInline(strings.TrimSpace(trimmed[2:])))
			continue
		}

		// Ordered list
		if m := latexOrderedListPattern.FindStringSubmatch(trimmed); m != nil {
			if inList != "enumerate" {
				closeList(srcLine)
				emit(srcLine, `\begin{enumerate}`)
				inList = "enumerate"
			}
			emit(srcLine, `  \item `+formatLatexInline(strings.TrimSpace(m[1])))
			continue
		}

		closeList(srcLine)

		// Explicit [TOC] marker
		if lowerTrim := strings.ToLower(trimmed); lowerTrim == "[toc]" || lowerTrim == "[[_toc_]]" {
			closeAbstract(srcLine)
			emit(srcLine, `\tableofcontents`)
			continue
		}

		// Image reference ![alt](src)
		if m := latexImagePattern.FindStringSubmatch(trimmed); m != nil {
			alt := strings.TrimSpace(m[1])
			rawSrc := strings.TrimSpace(m[2])
			target := parseMarkdownImageTarget(rawSrc)
			if alt == "" {
				alt = path.Base(target)
			}
			emit(srcLine, `\begin{figure}[htbp]`)
			emit(srcLine, `\centering`)
			if asset, reason, ok := resolver.resolve(rawSrc); ok {
				emit(srcLine, fmt.Sprintf(`%% Asset-SHA256: %s (%s:%s)`, asset.SHA256, asset.SourceKind, asset.SourceID))
				emit(srcLine, fmt.Sprintf(`\includegraphics[width=0.82\linewidth]{%s}`, asset.ZipPath))
			} else {
				texLine := len(out) + 1
				emit(srcLine, `\PackageError{research-workbench}{Unresolved figure asset}{Fix the manuscript image reference and export again.}`)
				assetDiags = append(assetDiags, latexDiagnostic{
					Line:       texLine,
					SourceLine: srcLine,
					Message:    reason,
				})
			}
			emit(srcLine, fmt.Sprintf(`\caption{%s}`, formatLatexInline(alt)))
			emit(srcLine, `\end{figure}`)
			continue
		}

		// Blockquote
		if strings.HasPrefix(trimmed, ">") {
			quote := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			emit(srcLine, fmt.Sprintf(`\begin{quote}%s\end{quote}`, formatLatexInline(quote)))
			continue
		}

		// Standalone figure/table caption
		if key, ok := paperCaptionOf(trimmed); ok {
			emit(srcLine, fmt.Sprintf(`%% 题注（%s %d）`, key.kind, key.num))
			emit(srcLine, fmt.Sprintf(`\begin{center}\textbf{%s}\end{center}`, formatLatexInline(trimmed)))
			continue
		}

		emit(srcLine, formatLatexInline(trimmed))
	}

	lastLine := max(1, len(lines))
	closeList(lastLine)
	closeAbstract(lastLine)
	if inDisplayMath {
		emit(lastLine, `\]`)
	}
	if fenceLen != 0 {
		emit(lastLine, `\end{lstlisting}`)
	}

	if strings.TrimSpace(bibContent) != "" {
		emit(lastLine, "")
		emit(lastLine, `\bibliographystyle{plain}`)
		emit(lastLine, `\bibliography{references}`)
	}
	emit(lastLine, "")
	emit(lastLine, `\end{document}`)

	var tex strings.Builder
	lineMap := make([]int, len(out))
	for idx, entry := range out {
		lineMap[idx] = entry.srcLine
		tex.WriteString(entry.text)
		tex.WriteByte('\n')
	}
	var assets []latexBundledAsset
	if resolver != nil {
		assets = resolver.assets
	}
	return tex.String(), lineMap, assets, assetDiags
}

func splitMarkdownTableRow(row string) []string {
	trimmed := strings.TrimSpace(row)
	trimmed = strings.TrimPrefix(trimmed, "|")
	trimmed = strings.TrimSuffix(trimmed, "|")
	parts := strings.Split(trimmed, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func formatLatexTableRow(cells []string) string {
	out := make([]string, len(cells))
	for i, c := range cells {
		out[i] = formatLatexInline(c)
	}
	return strings.Join(out, " & ")
}

// formatLatexInline converts Markdown inline constructs while preserving inline math ($...$) and \cite{...}.
func formatLatexInline(text string) string {
	var out strings.Builder
	i := 0
	n := len(text)
	for i < n {
		// Preserve inline math $...$
		if text[i] == '$' && (i+1 >= n || text[i+1] != '$') {
			end := strings.IndexByte(text[i+1:], '$')
			if end >= 0 {
				out.WriteString(text[i : i+1+end+1])
				i += end + 2
				continue
			}
		}
		// Preserve existing \cite{...} / \citep{...} / \citet{...}
		if strings.HasPrefix(text[i:], `\cite`) {
			if m := citeLatexPattern.FindStringIndex(text[i:]); m != nil && m[0] == 0 {
				out.WriteString(text[i : i+m[1]])
				i += m[1]
				continue
			}
		}
		// Convert [@key] or [@k1; @k2] to \cite{k1,k2}
		if text[i] == '[' && strings.HasPrefix(text[i:], "[@") {
			if m := citeBracketAtPattern.FindStringSubmatchIndex(text[i:]); m != nil && m[0] == 0 {
				rawKeys := text[i+m[2] : i+m[3]]
				var keys []string
				for _, part := range strings.Split(rawKeys, ";") {
					k := strings.TrimPrefix(strings.TrimSpace(part), "@")
					if k != "" {
						keys = append(keys, k)
					}
				}
				fmt.Fprintf(&out, `\cite{%s}`, strings.Join(keys, ","))
				i += m[1]
				continue
			}
		}
		// Convert [cite:key] to \cite{key}
		if text[i] == '[' && strings.HasPrefix(text[i:], "[cite:") {
			if m := citeColonPattern.FindStringSubmatchIndex(text[i:]); m != nil && m[0] == 0 {
				rawKeys := text[i+m[2] : i+m[3]]
				var keys []string
				for _, part := range strings.Split(rawKeys, ",") {
					k := strings.TrimSpace(part)
					if k != "" {
						keys = append(keys, k)
					}
				}
				fmt.Fprintf(&out, `\cite{%s}`, strings.Join(keys, ","))
				i += m[1]
				continue
			}
		}
		// Inline code `...`
		if text[i] == '`' {
			end := strings.IndexByte(text[i+1:], '`')
			if end >= 0 {
				code := text[i+1 : i+1+end]
				fmt.Fprintf(&out, `\texttt{%s}`, escapeLatexPlain(code))
				i += end + 2
				continue
			}
		}
		// Bold **...**
		if strings.HasPrefix(text[i:], "**") {
			end := strings.Index(text[i+2:], "**")
			if end > 0 {
				inner := text[i+2 : i+2+end]
				fmt.Fprintf(&out, `\textbf{%s}`, formatLatexInline(inner))
				i += end + 4
				continue
			}
		}
		// Italic *...*
		if text[i] == '*' && (i+1 < n && text[i+1] != ' ' && text[i+1] != '*') {
			end := strings.IndexByte(text[i+1:], '*')
			if end > 0 {
				inner := text[i+1 : i+1+end]
				fmt.Fprintf(&out, `\textit{%s}`, formatLatexInline(inner))
				i += end + 2
				continue
			}
		}
		// Plain character
		out.WriteString(escapeLatexPlain(text[i : i+1]))
		i++
	}
	return out.String()
}

func escapeLatexPlain(s string) string {
	return latexTextEscapes.Replace(strings.ReplaceAll(s, "$", `\$`))
}
