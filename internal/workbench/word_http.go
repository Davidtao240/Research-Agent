package workbench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"research-agent/internal/wordexport"
)

const wordExportSchema = `
	CREATE TABLE word_exports (
		version_id TEXT NOT NULL PRIMARY KEY REFERENCES workspace_versions(version_id),
		sha256 TEXT NOT NULL,
		docx BLOB NOT NULL,
		created_at TEXT NOT NULL
	);
	PRAGMA user_version = 8;
`

const (
	wordContentType      = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	wordVariantCacheDir  = "word-export-cache"
	maxWordMetaFieldLen  = 4096
)

type wordExportRequest struct {
	Preset             string `json:"preset,omitempty"`
	TemplateMaterialID string `json:"templateMaterialId,omitempty"`
	Title              string `json:"title,omitempty"`
	Author             string `json:"author,omitempty"`
	Date               string `json:"date,omitempty"`
	Abstract           string `json:"abstract,omitempty"`
}

type wordExport struct {
	Filename       string `json:"filename"`
	SourceSHA256   string `json:"sourceSha256"`
	SHA256         string `json:"sha256"`
	Size           int    `json:"size"`
	CreatedAt      string `json:"createdAt"`
	Preset         string `json:"preset,omitempty"`
	TemplateSHA256 string `json:"templateSha256,omitempty"`
	DownloadURL    string `json:"downloadUrl,omitempty"`
}

type wordVariantRecord struct {
	ProjectID      string `json:"projectId"`
	VersionID      string `json:"versionId"`
	Filename       string `json:"filename"`
	SourceSHA256   string `json:"sourceSha256"`
	Preset         string `json:"preset"`
	TemplateSHA256 string `json:"templateSha256,omitempty"`
	SHA256         string `json:"sha256"`
	Size           int    `json:"size"`
	CreatedAt      string `json:"createdAt"`
}

func wordFilename(name string) string {
	name = path.Base(name)
	return strings.TrimSuffix(name, path.Ext(name)) + ".docx"
}

func (s *Store) registerWord(mux *http.ServeMux, python string) {
	route := projectsPath + "/{id}/files/versions/{versionId}/word"
	mux.HandleFunc("GET "+route, s.handleWord(python, false))
	mux.HandleFunc("POST "+route, s.handleWord(python, true))
	mux.HandleFunc("GET "+route+"/download", s.handleWordDownload)
	mux.HandleFunc(route, methodNotAllowed("GET, HEAD, POST"))
	mux.HandleFunc(route+"/download", methodNotAllowed("GET, HEAD"))
}

func (s *Store) wordReceipt(ctx context.Context, source WorkspaceFile) (wordExport, error) {
	result := wordExport{
		Filename:     wordFilename(source.Path),
		SourceSHA256: source.SHA256,
		Preset:       wordexport.PresetDefault,
	}
	err := s.db.QueryRowContext(ctx, `SELECT sha256, length(docx), created_at FROM word_exports WHERE version_id = ?`,
		source.VersionID).Scan(&result.SHA256, &result.Size, &result.CreatedAt)
	return result, err
}

func wordVariantCacheKey(projectID, versionID, sourceSHA256, preset, templateSHA256 string, meta wordexport.Meta) string {
	payload, _ := json.Marshal([]string{
		"word-v2", projectID, versionID, sourceSHA256, preset, templateSHA256,
		meta.Title, meta.Author, meta.Date, meta.Abstract,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func (s *Store) wordVariantDir() string {
	return filepath.Join(filepath.Dir(s.objectsDir), wordVariantCacheDir)
}

func (s *Store) loadWordVariant(projectID, versionID, cacheKey string) (wordVariantRecord, []byte, bool) {
	if !validObjectDigest(cacheKey) {
		return wordVariantRecord{}, nil, false
	}
	dir := s.wordVariantDir()
	metaRaw, err := os.ReadFile(filepath.Join(dir, cacheKey+".json"))
	if err != nil {
		return wordVariantRecord{}, nil, false
	}
	var rec wordVariantRecord
	if err := json.Unmarshal(metaRaw, &rec); err != nil {
		return wordVariantRecord{}, nil, false
	}
	if rec.ProjectID != projectID || rec.VersionID != versionID || !validObjectDigest(rec.SHA256) {
		return wordVariantRecord{}, nil, false
	}
	body, err := os.ReadFile(filepath.Join(dir, cacheKey+".docx"))
	if err != nil || len(body) != rec.Size {
		return wordVariantRecord{}, nil, false
	}
	if fmt.Sprintf("%x", sha256.Sum256(body)) != rec.SHA256 {
		return wordVariantRecord{}, nil, false
	}
	return rec, body, true
}

func (s *Store) saveWordVariant(cacheKey string, rec wordVariantRecord, body []byte) error {
	dir := s.wordVariantDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	metaRaw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	docxTmp := filepath.Join(dir, "."+cacheKey+".docx.tmp")
	if err := os.WriteFile(docxTmp, body, 0o600); err != nil {
		return err
	}
	if err := os.Rename(docxTmp, filepath.Join(dir, cacheKey+".docx")); err != nil {
		_ = os.Remove(docxTmp)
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

func (s *Store) handleWord(python string, generate bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, projectID, versionID := r.Context(), r.PathValue("id"), r.PathValue("versionId")
		file, err := s.workspaceVersion(ctx, projectID, versionID)
		if err != nil {
			writeWorkspaceError(w, "read Word export source", err)
			return
		}
		switch strings.ToLower(path.Ext(file.Path)) {
		case ".md", ".markdown":
		default:
			writeError(w, http.StatusUnprocessableEntity, "FORMAT_UNSUPPORTED", "Word 导出支持已保存的 Markdown 稿件。")
			return
		}
		if !generate {
			receipt, err := s.wordReceipt(ctx, file)
			missing := errors.Is(err, sql.ErrNoRows)
			if err != nil && !missing {
				writeStoreError(w, "read Word export receipt", err)
				return
			}
			status := struct {
				Configured bool        `json:"configured"`
				File       *wordExport `json:"file"`
			}{Configured: python != ""}
			if !missing {
				status.File = &receipt
			}
			writeJSON(w, http.StatusOK, status)
			return
		}

		var input wordExportRequest
		if r.Body != nil && (r.ContentLength > 0 || r.Header.Get("Content-Type") != "") {
			if !readJSON(w, r, &input, 16<<10) {
				return
			}
		}
		preset, ok := wordexport.NormalizePreset(input.Preset)
		if !ok {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "Word 版式预设须为 default、zh_paper、thesis 或 course_report。")
			return
		}
		input.TemplateMaterialID = strings.TrimSpace(input.TemplateMaterialID)
		input.Title = strings.TrimSpace(input.Title)
		input.Author = strings.TrimSpace(input.Author)
		input.Date = strings.TrimSpace(input.Date)
		input.Abstract = strings.TrimSpace(input.Abstract)
		if len(input.Title) > maxWordMetaFieldLen || len(input.Author) > maxWordMetaFieldLen ||
			len(input.Date) > 128 || len(input.Abstract) > maxWordMetaFieldLen*2 {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "模板占位元信息超出长度限制。")
			return
		}

		isLegacyDefault := preset == wordexport.PresetDefault &&
			input.TemplateMaterialID == "" &&
			input.Title == "" && input.Author == "" && input.Date == "" && input.Abstract == ""

		if isLegacyDefault {
			receipt, err := s.wordReceipt(ctx, file)
			missing := errors.Is(err, sql.ErrNoRows)
			if err != nil && !missing {
				writeStoreError(w, "read Word export receipt", err)
				return
			}
			if !missing {
				writeJSON(w, http.StatusOK, receipt)
				return
			}
			if python == "" {
				writeError(w, http.StatusServiceUnavailable, "CAPABILITY_MISSING", "请先启用 Word 导出组件。")
				return
			}
			doc, err := s.readWorkspaceDocument(file)
			if err != nil {
				writeStoreError(w, "read Markdown for Word export", err)
				return
			}
			if strings.TrimSpace(doc.Content) == "" {
				writeError(w, http.StatusUnprocessableEntity, "EMPTY_DOCUMENT", "请先保存稿件正文。")
				return
			}
			renderCtx, stop := context.WithTimeout(ctx, 30*time.Second)
			defer stop()
			body, err := wordexport.Export(renderCtx, python, doc.Content)
			if err != nil {
				writeError(w, http.StatusUnprocessableEntity, "EXPORT_FAILED", "Word 生成失败。请检查排版组件和稿件格式。")
				return
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(body))
			if _, err := s.db.ExecContext(ctx, `INSERT INTO word_exports(version_id, sha256, docx, created_at)
				VALUES (?, ?, ?, ?) ON CONFLICT(version_id) DO NOTHING`, file.VersionID, digest, body, time.Now().UTC().Format(createdAtLayout)); err != nil {
				writeStoreError(w, "publish Word export", err)
				return
			}
			receipt, err = s.wordReceipt(ctx, file)
			if err != nil {
				writeStoreError(w, "read published Word receipt", err)
				return
			}
			writeJSON(w, http.StatusOK, receipt)
			return
		}

		var templateMaterial Material
		var templateSHA256 string
		if input.TemplateMaterialID != "" {
			mat, err := s.getMaterial(ctx, projectID, input.TemplateMaterialID)
			if err != nil {
				writeMaterialError(w, "read Word template material", err)
				return
			}
			if mat.Format != "word" && !strings.EqualFold(path.Ext(mat.Name), ".docx") {
				writeError(w, http.StatusUnprocessableEntity, "FORMAT_UNSUPPORTED", "Word 模板资料须为项目内的 .docx 文件。")
				return
			}
			templateMaterial = mat
			templateSHA256 = mat.SHA256
		}

		metaDate := input.Date
		if metaDate == "" && templateSHA256 != "" && len(file.CreatedAt) >= 10 {
			metaDate = file.CreatedAt[:10]
		}
		meta := wordexport.Meta{
			Title:    input.Title,
			Author:   input.Author,
			Date:     metaDate,
			Abstract: input.Abstract,
		}
		cacheKey := wordVariantCacheKey(projectID, file.VersionID, file.SHA256, preset, templateSHA256, meta)
		downloadURL := fmt.Sprintf("%s/%s/files/versions/%s/word/download?variant=%s",
			projectsPath, url.PathEscape(projectID), url.PathEscape(file.VersionID), cacheKey)

		if rec, _, hit := s.loadWordVariant(projectID, file.VersionID, cacheKey); hit {
			writeJSON(w, http.StatusOK, wordExport{
				Filename:       rec.Filename,
				SourceSHA256:   rec.SourceSHA256,
				SHA256:         rec.SHA256,
				Size:           rec.Size,
				CreatedAt:      rec.CreatedAt,
				Preset:         rec.Preset,
				TemplateSHA256: rec.TemplateSHA256,
				DownloadURL:    downloadURL,
			})
			return
		}

		if python == "" {
			writeError(w, http.StatusServiceUnavailable, "CAPABILITY_MISSING", "请先启用 Word 导出组件。")
			return
		}
		doc, err := s.readWorkspaceDocument(file)
		if err != nil {
			writeStoreError(w, "read Markdown for Word export", err)
			return
		}
		if strings.TrimSpace(doc.Content) == "" {
			writeError(w, http.StatusUnprocessableEntity, "EMPTY_DOCUMENT", "请先保存稿件正文。")
			return
		}

		var templateCopyPath string
		if templateSHA256 != "" {
			tmpDir, err := os.MkdirTemp("", "research-word-tpl-*")
			if err != nil {
				writeStoreError(w, "create Word template temp dir", err)
				return
			}
			defer os.RemoveAll(tmpDir)
			srcFile, err := s.openObject(templateMaterial.SHA256)
			if err != nil {
				writeStoreError(w, "open Word template object", err)
				return
			}
			templateCopyPath = filepath.Join(tmpDir, "template.docx")
			dstFile, err := os.OpenFile(templateCopyPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
			if err != nil {
				_ = srcFile.Close()
				writeStoreError(w, "stage Word template copy", err)
				return
			}
			_, copyErr := io.Copy(dstFile, srcFile)
			closeErr := errors.Join(srcFile.Close(), dstFile.Close())
			if copyErr != nil || closeErr != nil {
				writeStoreError(w, "copy Word template", errors.Join(copyErr, closeErr))
				return
			}
		}

		renderCtx, stop := context.WithTimeout(ctx, 30*time.Second)
		defer stop()
		body, err := wordexport.ExportWithOptions(renderCtx, python, doc.Content, wordexport.Options{
			Preset:       preset,
			TemplatePath: templateCopyPath,
			Meta:         meta,
		})
		if err != nil {
			if errors.Is(err, wordexport.ErrInvalidTemplate) {
				writeError(w, http.StatusUnprocessableEntity, "INVALID_TEMPLATE", wordexport.ErrInvalidTemplate.Error())
				return
			}
			writeError(w, http.StatusUnprocessableEntity, "EXPORT_FAILED", "Word 生成失败。请检查排版组件、模板文件与稿件格式。")
			return
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(body))
		now := time.Now().UTC().Format(createdAtLayout)
		rec := wordVariantRecord{
			ProjectID:      projectID,
			VersionID:      file.VersionID,
			Filename:       wordFilename(file.Path),
			SourceSHA256:   file.SHA256,
			Preset:         preset,
			TemplateSHA256: templateSHA256,
			SHA256:         digest,
			Size:           len(body),
			CreatedAt:      now,
		}
		if err := s.saveWordVariant(cacheKey, rec, body); err != nil {
			writeStoreError(w, "cache Word variant export", err)
			return
		}
		writeJSON(w, http.StatusOK, wordExport{
			Filename:       rec.Filename,
			SourceSHA256:   rec.SourceSHA256,
			SHA256:         rec.SHA256,
			Size:           rec.Size,
			CreatedAt:      rec.CreatedAt,
			Preset:         rec.Preset,
			TemplateSHA256: rec.TemplateSHA256,
			DownloadURL:    downloadURL,
		})
	}
}

func (s *Store) handleWordDownload(w http.ResponseWriter, r *http.Request) {
	ctx, projectID, versionID := r.Context(), r.PathValue("id"), r.PathValue("versionId")
	if variant := strings.TrimSpace(r.URL.Query().Get("variant")); variant != "" {
		if _, err := s.workspaceVersion(ctx, projectID, versionID); err != nil {
			writeWorkspaceError(w, "download Word export variant", err)
			return
		}
		rec, body, ok := s.loadWordVariant(projectID, versionID, variant)
		if !ok {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "该预设或模板 Word 导出记录不存在，请重新生成。")
			return
		}
		w.Header().Set("Content-Type", wordContentType)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": rec.Filename}))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Source-SHA256", rec.SourceSHA256)
		w.Header().Set("X-Word-Preset", rec.Preset)
		if rec.TemplateSHA256 != "" {
			w.Header().Set("X-Template-SHA256", rec.TemplateSHA256)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}
	var source string
	var body []byte
	err := s.db.QueryRowContext(ctx, `SELECT v.path, e.docx FROM word_exports e
		JOIN workspace_versions v ON v.version_id = e.version_id WHERE v.project_id = ? AND v.version_id = ?`,
		projectID, versionID).Scan(&source, &body)
	if err != nil {
		writeWorkspaceError(w, "download Word export", err)
		return
	}
	w.Header().Set("Content-Type", wordContentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": wordFilename(source)}))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
