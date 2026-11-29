package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"research-agent/internal/wordexport"
)

const workspaceComponentCheckPath = "/api/v1/workspace-components/check"

var componentVersionPattern = regexp.MustCompile(`(?i)\b(?:v)?\d+\.\d+(?:\.\d+){0,3}(?:[-+][0-9A-Za-z._-]+)?\b`)

type workspaceComponent struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Version string `json:"version,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
	Message string `json:"message"`
}

type workspaceComponentReport struct {
	Components []workspaceComponent `json:"components"`
}

func registerWorkspaceComponents(mux *http.ServeMux, assets fs.FS, python, font, latexBin, scriptPython, docxRenderer string) {
	var checks sync.Mutex
	mux.HandleFunc("POST "+workspaceComponentCheckPath, func(w http.ResponseWriter, r *http.Request) {
		if !checks.TryLock() {
			writeError(w, http.StatusConflict, "COMPONENT_CHECK_BUSY", "正在检查本机组件，请稍后重试。")
			return
		}
		defer checks.Unlock()
		start := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		pdf := probePDFResources(ctx, assets)
		word := probeWordExport(ctx, python)
		softwarePDF := probeSoftwarePDF(ctx, font)
		latex := probeLatexCompiler(ctx, latexBin)
		script := probeScriptPython(ctx, scriptPython)
		docxPages := probeDocxRenderer(ctx, docxRenderer)
		if r.Context().Err() != nil {
			return
		}
		slog.Debug("workspace components checked", "elapsed_ms", time.Since(start).Milliseconds(),
			"pdf_preview", pdf.Status, "word_export", word.Status, "software_pdf", softwarePDF.Status,
			"latex_compiler", latex.Status, "script_python", script.Status, "docx_render_pages", docxPages.Status)
		writeJSON(w, http.StatusOK, workspaceComponentReport{
			Components: []workspaceComponent{pdf, word, softwarePDF, latex, script, docxPages},
		})
	})
	mux.HandleFunc(workspaceComponentCheckPath, methodNotAllowed("POST"))
}

func probePDFResources(ctx context.Context, assets fs.FS) workspaceComponent {
	result := workspaceComponent{ID: "pdf.preview", Status: "unavailable",
		Message: "PDF 查看资源不完整。请重新构建工作台或更新本机包。"}
	if assets == nil {
		return result
	}
	const root = "pdf-resources"
	metadata, err := fs.ReadFile(assets, root+"/version.json")
	var release struct{ Version string }
	if err != nil || json.Unmarshal(metadata, &release) != nil || strings.TrimSpace(release.Version) == "" {
		return result
	}
	workers, err := fs.Glob(assets, "assets/pdf.worker*.mjs")
	if err != nil || len(workers) != 1 {
		return result
	}
	worker, err := fs.Stat(assets, workers[0])
	if err != nil || !worker.Mode().IsRegular() || worker.Size() == 0 {
		return result
	}
	for _, name := range []string{
		"cmaps/Adobe-GB1-UCS2.bcmap", "iccs/CGATS001Compat-v2-micro.icc",
		"standard_fonts/LiberationSans-Regular.ttf", "wasm/openjpeg.wasm",
	} {
		info, err := fs.Stat(assets, root+"/"+name)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return result
		}
	}
	bytes := worker.Size()
	if err := fs.WalkDir(assets, root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			bytes += info.Size()
		}
		return nil
	}); err != nil {
		return result
	}
	result.Status, result.Version, result.Bytes = "ready", release.Version, bytes
	result.Message = "已找到 PDF 查看器的工作线程和支持资源。"
	return result
}

func probeWordExport(ctx context.Context, python string) workspaceComponent {
	result := workspaceComponent{ID: "docx.export", Status: "unconfigured",
		Message: "请设置 RESEARCH_WORD_PYTHON，指定装有 python-docx 的解释器。"}
	if python == "" {
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	version, err := wordexport.Probe(ctx, python)
	if err != nil {
		result.Status, result.Message = "unavailable", "无法生成并读回 Word 样例。请检查解释器和 python-docx。"
		if errors.Is(err, context.DeadlineExceeded) {
			result.Message = "Word 样例检查超时。请检查配置的解释器。"
		}
		return result
	}
	result.Status, result.Version = "ready", version
	result.Message = "已生成并读回包含中文标题的 Word 样例。"
	return result
}

func probeSoftwarePDF(ctx context.Context, font string) workspaceComponent {
	result := workspaceComponent{ID: "pdf.software.export", Status: "unconfigured",
		Message: "请设置 RESEARCH_PDF_FONT，指定可嵌入的 TrueType 字体。"}
	if font == "" {
		return result
	}
	result.Status, result.Message = "unavailable", "无法读取配置的 TrueType 字体文件。"
	fontData, err := loadSoftwarePDFFont(ctx, font)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			result.Message = "鉴别材料 PDF 样例检查超时，请重试。"
		}
		return result
	}
	result.Bytes = int64(len(fontData))
	body, pages, err := renderSoftwareArtifactPDF(ctx, fontData, "组件检查", "V1.0", "manuscript", "中文和 English 样例。")
	switch {
	case errors.Is(err, errSoftwarePDFGlyph):
		result.Message = "当前字体缺少样例所用的字形，请更换支持中英文的字体。"
	case errors.Is(err, context.DeadlineExceeded):
		result.Message = "鉴别材料 PDF 样例检查超时，请重试。"
	case errors.Is(err, errSoftwarePDFFont):
		result.Message = "无法嵌入配置的字体。请检查字体格式和嵌入权限。"
	case err != nil || pages != 1 || len(body) == 0:
		result.Message = "无法生成鉴别材料 PDF 样例。请检查配置的字体。"
	default:
		result.Status, result.Message = "ready", "已用配置的字体生成一页中英文鉴别材料 PDF。"
		result.Version = softwarePDFEngineVersion
	}
	return result
}

func probeExecutableVersion(ctx context.Context, bin string) (string, error) {
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		return "", errors.New("not an executable file")
	}
	probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, resolved, "--version")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return sanitizeComponentVersion(out.String(), bin), nil
}

func sanitizeComponentVersion(output, bin string) string {
	firstLine := ""
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if line != "" {
			firstLine = line
			break
		}
	}
	if match := componentVersionPattern.FindString(firstLine); match != "" {
		return match
	}
	base := filepath.Base(bin)
	cleaned := strings.ReplaceAll(firstLine, bin, "")
	if base != "" {
		cleaned = strings.ReplaceAll(cleaned, base, "")
	}
	cleaned = strings.TrimSpace(cleaned)
	if len(cleaned) > 48 {
		cleaned = cleaned[:48]
	}
	return cleaned
}

func probeLatexCompiler(ctx context.Context, latexBin string) workspaceComponent {
	result := workspaceComponent{
		ID:      "latex.compiler",
		Status:  "unconfigured",
		Message: "请设置 RESEARCH_LATEX_BIN，指定本机 LaTeX 编译器（如 xelatex）。未配置时仍可导出 .tex 源码。",
	}
	if latexBin == "" {
		return result
	}
	version, err := probeExecutableVersion(ctx, latexBin)
	if err != nil {
		result.Status = "unavailable"
		result.Message = "无法运行配置的 LaTeX 编译器，请检查可执行文件路径与权限。"
		if errors.Is(err, context.DeadlineExceeded) {
			result.Message = "LaTeX 编译器版本检测超时，请检查配置。"
		}
		return result
	}
	result.Status = "ready"
	result.Version = version
	result.Message = "已检测到可用的 LaTeX 编译器，支持可选 PDF 编译诊断。"
	return result
}

func probeScriptPython(ctx context.Context, scriptPython string) workspaceComponent {
	result := workspaceComponent{
		ID:      "script.python",
		Status:  "unconfigured",
		Message: "请设置 RESEARCH_SCRIPT_PYTHON，指定受限脚本运行器所用的 Python 解释器。",
	}
	if scriptPython == "" {
		return result
	}
	version, err := probeExecutableVersion(ctx, scriptPython)
	if err != nil {
		result.Status = "unavailable"
		result.Message = "无法运行配置的受限脚本 Python 解释器，请检查路径与权限。"
		if errors.Is(err, context.DeadlineExceeded) {
			result.Message = "受限脚本 Python 解释器检测超时，请检查配置。"
		}
		return result
	}
	result.Status = "ready"
	result.Version = version
	result.Message = "已检测到可用的受限脚本 Python 解释器。"
	return result
}

func probeDocxRenderer(ctx context.Context, docxRenderer string) workspaceComponent {
	result := workspaceComponent{
		ID:      "docx.render.pages",
		Status:  "unconfigured",
		Message: "请设置 RESEARCH_DOCX_RENDERER（支持 LibreOffice soffice、wps-com 或自定义转换脚本），用于 DOCX 真分页渲染与页数核对。",
	}
	mode := detectDocxRendererMode(docxRenderer)
	if mode == "" {
		return result
	}
	if mode == "wps-com" {
		if runtime.GOOS != "windows" {
			result.Status = "unavailable"
			result.Message = "wps-com 真分页渲染仅支持 Windows 环境。"
			return result
		}
		probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		cmd := exec.CommandContext(probeCtx, "powershell", "-NoProfile", "-NonInteractive", "-Command",
			`if (Test-Path 'Registry::HKEY_CLASSES_ROOT\KWPS.Application') { 'wps-com' } elseif (Test-Path 'Registry::HKEY_CLASSES_ROOT\Word.Application') { 'word-com' } else { exit 1 }`)
		out, err := cmd.Output()
		if err != nil {
			result.Status = "unavailable"
			result.Message = "未检测到可用的 WPS/Word COM 组件，请确认本机已安装 WPS 或 Office。"
			return result
		}
		result.Status = "ready"
		result.Version = strings.TrimSpace(string(out))
		result.Message = "已检测到可用的本机 Office/WPS COM 真分页渲染组件。"
		return result
	}
	version, err := probeExecutableVersion(ctx, docxRenderer)
	if err != nil {
		result.Status = "unavailable"
		result.Message = "无法运行配置的 DOCX 真分页渲染器，请检查可执行文件路径与权限。"
		if errors.Is(err, context.DeadlineExceeded) {
			result.Message = "DOCX 真分页渲染器检测超时，请检查配置。"
		}
		return result
	}
	result.Status = "ready"
	result.Version = version
	result.Message = "已检测到可用的 DOCX 真分页渲染器，支持真实分页预览与页数核对。"
	return result
}
