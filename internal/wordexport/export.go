// Package wordexport converts manuscript text to editable Word documents.
package wordexport

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

//go:embed export_docx.py
var workerScript string

// Preset identifiers supported by the Word exporter.
const (
	PresetDefault      = "default"
	PresetZhPaper      = "zh_paper"
	PresetThesis       = "thesis"
	PresetCourseReport = "course_report"
)

// ErrInvalidTemplate indicates that the supplied DOCX template could not be opened or parsed.
var ErrInvalidTemplate = errors.New("Word 模板文件损坏或无法读取，请确认上传的是有效的 .docx 模板。")

// NormalizePreset validates and normalizes a Word style preset name.
func NormalizePreset(preset string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "", PresetDefault:
		return PresetDefault, true
	case PresetZhPaper:
		return PresetZhPaper, true
	case PresetThesis:
		return PresetThesis, true
	case PresetCourseReport:
		return PresetCourseReport, true
	default:
		return "", false
	}
}

// Meta carries optional placeholder values substituted into DOCX templates.
type Meta struct {
	Title    string `json:"title,omitempty"`
	Author   string `json:"author,omitempty"`
	Date     string `json:"date,omitempty"`
	Abstract string `json:"abstract,omitempty"`
}

// Options configures preset formatting and optional school/journal DOCX template mapping.
type Options struct {
	Preset       string
	TemplatePath string
	Meta         Meta
}

// Export converts a UTF-8 Markdown manuscript to DOCX bytes. It supports ATX
// headings, paragraphs, simple emphasis, inline and fenced code, flat lists,
// and pipe tables. The worker reads the manuscript only from standard input.
// The operator-configured interpreter must have python-docx installed in its
// system or virtual environment site-packages.
func Export(ctx context.Context, pythonExecutable string, source string) ([]byte, error) {
	return exportDocument(ctx, pythonExecutable, strings.NewReader(source))
}

// ExportWithOptions converts a Markdown manuscript to DOCX using an optional style preset
// and/or an existing DOCX template copy with placeholder substitution.
func ExportWithOptions(ctx context.Context, pythonExecutable string, source string, opts Options) ([]byte, error) {
	preset, ok := NormalizePreset(opts.Preset)
	if !ok {
		return nil, fmt.Errorf("unsupported Word preset %q", opts.Preset)
	}
	templatePath := strings.TrimSpace(opts.TemplatePath)
	hasMeta := opts.Meta != (Meta{})
	if preset == PresetDefault && templatePath == "" && !hasMeta {
		return Export(ctx, pythonExecutable, source)
	}
	workerArgs := []string{"--preset", preset}
	if templatePath != "" {
		workerArgs = append(workerArgs, "--template", templatePath)
	}
	if hasMeta {
		rawMeta, err := json.Marshal(opts.Meta)
		if err != nil {
			return nil, fmt.Errorf("encode Word template metadata: %w", err)
		}
		workerArgs = append(workerArgs, "--meta-json", string(rawMeta))
	}
	return exportDocument(ctx, pythonExecutable, strings.NewReader(source), workerArgs...)
}

var docxVersionPattern = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]{0,39}$`)

// Probe exports and reopens a fixed sample in the configured environment.
func Probe(ctx context.Context, pythonExecutable string) (string, error) {
	output, err := exportDocument(ctx, pythonExecutable, strings.NewReader("# 组件检查\n\nWord 样例。\n"), "--probe")
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(output))
	if !docxVersionPattern.MatchString(version) {
		return "", errors.New("Word component probe returned an invalid version")
	}
	return version, nil
}

// Figure describes an already validated flow diagram and its editable caption.
type Figure struct {
	Caption string       `json:"caption"`
	Nodes   []FigureNode `json:"nodes"`
	Edges   []FigureEdge `json:"edges"`
}

// FigureNode positions a node's top-left corner on the diagram canvas.
type FigureNode struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	X     int    `json:"x"`
	Y     int    `json:"y"`
}

// FigureEdge connects two node IDs in the same diagram.
type FigureEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ExportWithFigures appends validated flow diagrams to an editable manuscript.
// Figure export requires Pillow and an operator-configured local font with
// coverage for the labels. An empty figure list uses the plain Export path.
func ExportWithFigures(ctx context.Context, pythonExecutable, fontPath, source string, figures []Figure) ([]byte, error) {
	if len(figures) == 0 {
		return Export(ctx, pythonExecutable, source)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(fontPath) == "" {
		return nil, errors.New("Word figure export requires a configured font file")
	}
	payload, err := json.Marshal(struct {
		FontPath string   `json:"fontPath"`
		Source   string   `json:"source"`
		Figures  []Figure `json:"figures"`
	}{FontPath: fontPath, Source: source, Figures: figures})
	if err != nil {
		return nil, fmt.Errorf("encode Word figure export: %w", err)
	}
	return exportDocument(ctx, pythonExecutable, bytes.NewReader(payload), "--figures")
}

func exportDocument(ctx context.Context, pythonExecutable string, input io.Reader, workerArgs ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(pythonExecutable) == "" {
		return nil, errors.New("Word export requires a configured Python executable")
	}

	// Isolated mode keeps the service's working directory and user site out
	// of Python's import path while retaining the selected interpreter's venv.
	args := append([]string{"-I", "-B", "-c", workerScript}, workerArgs...)
	cmd := exec.CommandContext(ctx, pythonExecutable, args...)
	cmd.Env = pythonEnvironment(os.Environ())
	cmd.Stdin = input
	cmd.Stderr = io.Discard
	output, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			switch exitErr.ExitCode() {
			case 3:
				return nil, errors.New("Word export requires python-docx in the configured Python environment")
			case 4:
				return nil, errors.New("Word figure export requires Pillow in the configured Python environment")
			case 5:
				return nil, errors.New("Word figure export could not load the configured font file")
			case 6:
				return nil, ErrInvalidTemplate
			case 7:
				return nil, errors.New("Word export received invalid preset or template metadata")
			}
		}
		return nil, fmt.Errorf("export Word document: %w", err)
	}
	if len(output) == 0 {
		return nil, errors.New("Word export produced an empty document")
	}
	return output, nil
}

func pythonEnvironment(parent []string) []string {
	// An allowlist avoids passing model provider credentials under any name.
	// Keep paths, locale and temporary-directory settings used during startup.
	env := make([]string, 0, len(parent))
	for _, entry := range parent {
		name, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(name) {
		case "PATH", "PATHEXT", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC",
			"TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "HOMEDRIVE", "HOMEPATH",
			"APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE":
			env = append(env, entry)
		}
	}
	return env
}
