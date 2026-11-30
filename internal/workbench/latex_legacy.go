package workbench

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const legacyLatexPDFDirectory = "latex-pdf-cache"

// Older releases kept the last successful PDF beside the database. Import it
// before serving requests so the next backup contains both receipt and bytes.
func (s *Store) importLegacyLatexPDFs(ctx context.Context) error {
	workspace, err := os.OpenRoot(filepath.Dir(s.objectsDir))
	if err != nil {
		return err
	}
	defer workspace.Close()
	info, err := workspace.Lstat(legacyLatexPDFDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		slog.Warn("忽略无效的旧版 LaTeX 成品目录")
		return nil
	}
	legacy, err := workspace.OpenRoot(legacyLatexPDFDirectory)
	if err != nil {
		return err
	}
	defer legacy.Close()
	entries, err := fs.ReadDir(legacy.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		stem, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !entry.Type().IsRegular() || !validObjectDigest(stem) {
			continue
		}
		if err := s.importLegacyLatexPDF(ctx, legacy, stem); err != nil {
			if !errors.Is(err, errInvalidLegacyLatexPDF) {
				return err
			}
			slog.Warn("忽略无法核验的旧版 LaTeX 成品", "entry", stem)
		}
	}
	return nil
}

var errInvalidLegacyLatexPDF = errors.New("旧版 LaTeX 成品校验失败")

func (s *Store) importLegacyLatexPDF(ctx context.Context, legacy *os.Root, stem string) error {
	var rec struct {
		ProjectID string `json:"projectId"`
		latexLastGoodPDF
	}
	meta, err := openLegacyLatexFile(legacy, stem+".json")
	if err != nil {
		return err
	}
	const maxMetadata = 16 << 10
	raw, err := io.ReadAll(io.LimitReader(meta, maxMetadata+1))
	_ = meta.Close()
	if err != nil {
		return err
	}
	if len(raw) > maxMetadata || json.Unmarshal(raw, &rec) != nil || !validWorkspacePath(rec.SourcePath) ||
		!validObjectDigest(rec.PdfSHA256) || rec.PdfSize <= 0 || rec.PdfSize > maxRestoreUploadBytes ||
		computeDigest([]byte("latex-last-good-v1\x00"+rec.ProjectID+"\x00"+rec.SourcePath)) != stem {
		return errInvalidLegacyLatexPDF
	}
	preset, ok := normalizeLatexPreset(rec.Preset)
	if _, err := time.Parse(createdAtLayout, rec.CompiledAt); !ok || err != nil {
		return errInvalidLegacyLatexPDF
	}
	id := computeDigest([]byte("latex-legacy-artifact\x00" + stem + "\x00" + rec.PdfSHA256 + "\x00" + rec.CompiledAt))
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM latex_pdf_artifacts WHERE artifact_id = ?)`, id).Scan(&exists); err != nil || exists {
		return err
	}
	source, err := s.workspaceVersion(ctx, rec.ProjectID, rec.VersionID)
	if errors.Is(err, sql.ErrNoRows) {
		return errInvalidLegacyLatexPDF
	}
	if err != nil {
		return err
	}
	if source.Path != rec.SourcePath || source.SHA256 != rec.SourceSHA256 {
		return errInvalidLegacyLatexPDF
	}
	pdf, err := openLegacyLatexFile(legacy, stem+".pdf")
	if err != nil {
		return err
	}
	defer pdf.Close()
	body := bufio.NewReader(pdf)
	header, err := body.Peek(5)
	if err != nil || string(header) != "%PDF-" {
		return errInvalidLegacyLatexPDF
	}
	staged, err := os.CreateTemp(s.objectsDir, ".legacy-latex-")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	defer staged.Close()
	copied, err := copyBackupFile(ctx, staged, io.LimitReader(body, int64(rec.PdfSize)+1))
	if err != nil {
		return err
	}
	if copied.Size != int64(rec.PdfSize) || copied.SHA256 != rec.PdfSHA256 {
		return errInvalidLegacyLatexPDF
	}
	if err := s.publishObject(staged, copied.SHA256); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO latex_pdf_artifacts
		(artifact_id, project_id, source_version_id, source_path, source_sha256, preset, pdf_filename, pdf_sha256, pdf_size, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(artifact_id) DO NOTHING`, id, rec.ProjectID, source.VersionID, source.Path,
		source.SHA256, preset, pdfFilenameFor(source.Path), copied.SHA256, copied.Size, rec.CompiledAt)
	return err
}

func openLegacyLatexFile(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
		return nil, errInvalidLegacyLatexPDF
	}
	if err != nil {
		return nil, err
	}
	return root.Open(name)
}
