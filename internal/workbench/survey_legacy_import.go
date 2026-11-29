package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"research-agent/internal/survey"
)

const (
	legacySurveyImportTimeout = 20 * time.Second
	maxLegacySurveyStderr     = 4 << 10
)

const legacySurveyImportBootstrap = `
import csv
import json
import math
import socket
import sys

def _deny_network(*args, **kwargs):
    raise PermissionError("受限转换模式禁止网络访问")

socket.socket = _deny_network
socket.create_connection = _deny_network
socket.create_server = _deny_network
socket.socketpair = _deny_network
socket.fromfd = _deny_network
if hasattr(socket, "SocketType"):
    socket.SocketType = _deny_network

try:
    import _socket
    _socket.socket = _deny_network
    if hasattr(_socket, "socketpair"):
        _socket.socketpair = _deny_network
except Exception:
    pass

mode = sys.argv[1]
input_path = sys.argv[2]
ext = sys.argv[3].lower()
sheet_name = sys.argv[4] if len(sys.argv) > 4 else ""

def _fmt_cell(val):
    if val is None:
        return ""
    if isinstance(val, float):
        if math.isnan(val) or math.isinf(val):
            return ""
        if val.is_integer():
            return str(int(val))
        return repr(val)
    return str(val)

if ext == ".xls":
    try:
        import xlrd
    except ImportError:
        sys.stderr.write("CAPABILITY_MISSING:xlrd\n")
        sys.exit(3)
    wb = xlrd.open_workbook(input_path)
    if mode == "sheets":
        sys.stdout.write(json.dumps(list(wb.sheet_names()), ensure_ascii=False))
        sys.exit(0)
    if sheet_name:
        sheet = wb.sheet_by_name(sheet_name)
    else:
        sheet = wb.sheet_by_index(0)
    writer = csv.writer(sys.stdout, lineterminator="\n")
    for row_idx in range(sheet.nrows):
        writer.writerow([_fmt_cell(sheet.cell_value(row_idx, col_idx)) for col_idx in range(sheet.ncols)])
    sys.exit(0)

if ext == ".sav":
    try:
        import pyreadstat
    except ImportError:
        sys.stderr.write("CAPABILITY_MISSING:pyreadstat\n")
        sys.exit(3)
    if mode == "sheets":
        sys.stderr.write("SAV 文件不包含工作表。\n")
        sys.exit(2)
    df, _meta = pyreadstat.read_sav(input_path)
    writer = csv.writer(sys.stdout, lineterminator="\n")
    writer.writerow([str(col) for col in df.columns])
    for row in df.itertuples(index=False, name=None):
        writer.writerow([_fmt_cell(v) for v in row])
    sys.exit(0)

sys.stderr.write("不支持的旧版问卷格式。\n")
sys.exit(2)
`

type surveyCapabilityError struct {
	message string
}

func (e *surveyCapabilityError) Error() string { return e.message }

func resolveSurveyPython(config HandlerConfig) string {
	if py := strings.TrimSpace(config.SurveyPython); py != "" {
		return py
	}
	return strings.TrimSpace(config.ScriptPython)
}

func missingSurveyCapabilityError(ext string, interpreterMissing bool) error {
	switch strings.ToLower(ext) {
	case ".xls":
		if interpreterMissing {
			return &surveyCapabilityError{
				message: "导入旧版 Excel（.xls）需要配置环境变量 RESEARCH_SURVEY_PYTHON（或 RESEARCH_SCRIPT_PYTHON），并在对应 Python 环境中安装 xlrd（pip install xlrd）。",
			}
		}
		return &surveyCapabilityError{
			message: "当前配置的 Python 环境未安装 xlrd，无法读取旧版 Excel（.xls）文件。请在目标环境中运行 pip install xlrd 后重试，或先转换为 XLSX/CSV。",
		}
	case ".sav":
		if interpreterMissing {
			return &surveyCapabilityError{
				message: "导入 SPSS（.sav）需要配置环境变量 RESEARCH_SURVEY_PYTHON（或 RESEARCH_SCRIPT_PYTHON），并在对应 Python 环境中安装 pyreadstat（pip install pyreadstat）。",
			}
		}
		return &surveyCapabilityError{
			message: "当前配置的 Python 环境未安装 pyreadstat，无法读取 SPSS（.sav）文件。请在目标环境中运行 pip install pyreadstat 后重试，或先导出为 CSV。",
		}
	default:
		return errSurveyFormat
	}
}

func (s *Store) convertLegacySurveyMaterial(ctx context.Context, material Material, mode, sheet, pythonExecutable string) ([]byte, error) {
	ext := strings.ToLower(filepath.Ext(material.Name))
	if ext != ".xls" && ext != ".sav" {
		return nil, errSurveyFormat
	}
	if material.Size > maxSurveyBytes {
		if ext == ".xls" {
			return nil, errSurveyWorkbookTooLarge
		}
		return nil, errSurveyTooLarge
	}
	if strings.TrimSpace(pythonExecutable) == "" {
		return nil, missingSurveyCapabilityError(ext, true)
	}

	sandboxDir, err := os.MkdirTemp("", "research-survey-import-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(sandboxDir)

	tmpDir := filepath.Join(sandboxDir, "tmp")
	if err := os.Mkdir(tmpDir, 0o700); err != nil {
		return nil, err
	}

	source, err := s.openObject(material.SHA256)
	if err != nil {
		return nil, err
	}
	inputPath := filepath.Join(sandboxDir, "input"+ext)
	staged, err := os.OpenFile(inputPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = source.Close()
		return nil, err
	}
	copied, copyErr := io.Copy(staged, io.LimitReader(source, maxSurveyBytes+1))
	closeErr := errors.Join(source.Close(), staged.Close())
	if copyErr != nil || closeErr != nil {
		return nil, errors.Join(copyErr, closeErr)
	}
	if copied > maxSurveyBytes {
		if ext == ".xls" {
			return nil, errSurveyWorkbookTooLarge
		}
		return nil, errSurveyTooLarge
	}

	runCtx, cancel := context.WithTimeout(ctx, legacySurveyImportTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		runCtx,
		pythonExecutable,
		"-I", "-B", "-X", "utf8",
		"-c", legacySurveyImportBootstrap,
		mode, inputPath, ext, sheet,
	)
	cmd.Dir = sandboxDir
	cmd.Env = restrictedScriptEnv(os.Environ(), tmpDir, sandboxDir, inputPath)
	cmd.WaitDelay = 2 * time.Second

	stdoutBuf := newBoundedLogBuffer(maxSurveyBytes + 1)
	stderrBuf := newBoundedLogBuffer(maxLegacySurveyStderr)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	runErr := cmd.Run()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return nil, asSurveyAnalysisError(errors.New("转换旧版问卷文件超时，请检查文件大小或格式。"))
	}
	stderrText, _ := stderrBuf.text()
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return nil, missingSurveyCapabilityError(ext, true)
		}
		if exitErr.ExitCode() == 3 || strings.Contains(stderrText, "CAPABILITY_MISSING:") {
			return nil, missingSurveyCapabilityError(ext, false)
		}
		return nil, asSurveyAnalysisError(fmt.Errorf("无法解析 %s 文件，请确认文件未损坏且格式正确。", strings.ToUpper(strings.TrimPrefix(ext, "."))))
	}

	rawOut := stdoutBuf.buf.Bytes()
	if len(rawOut) > maxSurveyBytes || stdoutBuf.truncated {
		return nil, errSurveyTooLarge
	}
	result := make([]byte, len(rawOut))
	copy(result, rawOut)
	return result, nil
}

func (s *Store) listLegacySurveySheets(ctx context.Context, material Material, pythonExecutable string) ([]string, error) {
	raw, err := s.convertLegacySurveyMaterial(ctx, material, "sheets", "", pythonExecutable)
	if err != nil {
		return nil, err
	}
	var sheets []string
	if err := json.Unmarshal(raw, &sheets); err != nil || len(sheets) == 0 {
		return nil, asSurveyAnalysisError(errors.New("未能从 XLS 工作簿中读取有效工作表列表。"))
	}
	return sheets, nil
}

func (s *Store) analyzeLegacySurveyMaterial(ctx context.Context, material Material, options survey.Options, pythonExecutable string) (survey.Report, error) {
	ext := strings.ToLower(filepath.Ext(material.Name))
	if ext == ".sav" && options.Sheet != "" {
		return survey.Report{}, asSurveyAnalysisError(errors.New("SAV 资料没有工作表。"))
	}
	csvBytes, err := s.convertLegacySurveyMaterial(ctx, material, "convert", options.Sheet, pythonExecutable)
	if err != nil {
		return survey.Report{}, err
	}
	csvOptions := options
	csvOptions.Sheet = ""
	report, err := survey.Analyze(bytes.NewReader(csvBytes), csvOptions)
	return report, asSurveyAnalysisError(err)
}
