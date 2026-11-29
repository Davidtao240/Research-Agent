package wordexport

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestPythonEnvironmentKeepsOnlyStartupVariables(t *testing.T) {
	parent := []string{
		"Path=interpreter-path",
		"SystemRoot=windows-path",
		"TEMP=temp-path",
		"HOME=home-path",
		"LANG=locale",
		"OPENAI_API_KEY=example",
		"RESEARCH_MODEL_TOKEN=example",
		"PROVIDER_CUSTOM_CREDENTIAL=example",
		"PYTHONPATH=injected-path",
		"PYTHONHOME=injected-path",
		"=C:=working-directory",
	}
	want := parent[:5]
	if got := pythonEnvironment(parent); !reflect.DeepEqual(got, want) {
		t.Fatalf("worker environment = %v, want %v", got, want)
	}
	if got := pythonEnvironment(nil); got == nil || len(got) != 0 {
		t.Fatalf("empty environment must be non-nil to avoid implicit inheritance, got %v", got)
	}
}

func TestExportReturnsErrorWithoutBytes(t *testing.T) {
	if output, err := Export(context.Background(), "", "manuscript"); err == nil || output != nil {
		t.Fatalf("unconfigured Python returned %d bytes and error %v", len(output), err)
	}
	missing := filepath.Join(t.TempDir(), "missing-python.exe")
	if output, err := Export(context.Background(), missing, "manuscript"); err == nil || output != nil {
		t.Fatalf("missing Python returned %d bytes and error %v", len(output), err)
	}
}

func TestExportReturnsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	output, err := Export(ctx, "unused-python", "manuscript")
	if !errors.Is(err, context.Canceled) || output != nil {
		t.Fatalf("canceled export returned %d bytes and error %v", len(output), err)
	}
}

func TestExportReopensAsEditableWordDocument(t *testing.T) {
	python := os.Getenv("WORDEXPORT_TEST_PYTHON")
	if python == "" {
		t.Skip("set WORDEXPORT_TEST_PYTHON to a Python executable with python-docx")
	}
	source := "# 中文标题\r\n\r\nA **bold** and _italic_ paragraph with `a * b`.\r\nContinued text.\r\n\r\n" +
		"- 第一项\n- Second item\n\n3. Third step\n4. Fourth step\n\n" +
		"| 指标 | Value |\n| :--- | ---: |\n| **样本** | 10 |\n| escaped \\| pipe | `a\\|b` |\n## Notes | next steps\n\n" +
		"[local](file:///missing.txt) ![remote](https://example.invalid/image.png) <script>plain</script>\n\n" +
		"```text\n# literal heading\n- literal item\n```\n\nTrailing text with a control: \x00\n"
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	output, err := Export(ctx, python, source)
	if err != nil {
		t.Fatal(err)
	}
	const reopen = `
from io import BytesIO
import sys
from docx import Document
from docx.oxml.ns import qn
from docx.enum.text import WD_ALIGN_PARAGRAPH

doc = Document(BytesIO(sys.stdin.buffer.read()))
heading, body, first, second, third, fourth, notes, inert, fenced, trailing = doc.paragraphs
assert notes.text == 'Notes | next steps' and notes.style.name == 'Heading 2'
assert heading.text == '中文标题' and heading.style.name == 'Heading 1'
fonts = heading.style.element.rPr.rFonts
assert fonts.get(qn('w:eastAsia')) == 'Microsoft YaHei'
assert body.text == 'A bold and italic paragraph with a * b. Continued text.'
assert any(run.text == 'bold' and run.bold for run in body.runs)
assert any(run.text == 'italic' and run.italic for run in body.runs)
assert any(run.text == 'a * b' and run.font.name == 'Consolas' for run in body.runs)
assert first.text == '第一项' and first.style.name == second.style.name == 'List Bullet'
assert third.text == 'Third step' and third.style.name == fourth.style.name == 'List Number'
num_id = third._p.pPr.numPr.numId.val
assert num_id == fourth._p.pPr.numPr.numId.val
numbering = doc.part.numbering_part.element
assert numbering.xpath(f'./w:num[@w:numId={num_id}]/w:lvlOverride/w:startOverride')[0].val == 3
assert len(doc.tables) == 1
table = doc.tables[0]
assert [[cell.text for cell in row.cells] for row in table.rows] == [
    ['指标', 'Value'], ['样本', '10'], ['escaped | pipe', 'a|b'],
]
assert table.cell(1, 0).paragraphs[0].runs[0].bold
assert table.cell(1, 1).paragraphs[0].alignment == WD_ALIGN_PARAGRAPH.RIGHT
assert inert.text == '[local](file:///missing.txt) ![remote](https://example.invalid/image.png) <script>plain</script>'
assert not any(rel.is_external for rel in doc.part.rels.values())
assert fenced.text == '# literal heading\n- literal item'
assert trailing.text == 'Trailing text with a control: \ufffd'
`
	check := exec.CommandContext(ctx, python, "-I", "-B", "-c", reopen)
	check.Env = pythonEnvironment(os.Environ())
	check.Stdin = bytes.NewReader(output)
	if log, err := check.CombinedOutput(); err != nil {
		t.Fatalf("reopen Word document: %v\n%s", err, log)
	}
}

func TestWordExportPresetNormalizationAndValidation(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"", PresetDefault, true},
		{"default", PresetDefault, true},
		{"zh_paper", PresetZhPaper, true},
		{"THESIS", PresetThesis, true},
		{"course_report", PresetCourseReport, true},
		{"unknown_preset", "", false},
	} {
		got, ok := NormalizePreset(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("NormalizePreset(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	if _, err := ExportWithOptions(context.Background(), "unused-python", "body", Options{Preset: "bad"}); err == nil {
		t.Fatal("expected error for unsupported preset")
	}
}

func TestWordExportPresetsAndTemplateMapping(t *testing.T) {
	python := os.Getenv("WORDEXPORT_TEST_PYTHON")
	if python == "" {
		t.Skip("set WORDEXPORT_TEST_PYTHON to a Python executable with python-docx")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	markdown := "# 研究正文标题\n\n这是正文段落，包含**加粗**内容。\n\n| 指标 | 数值 |\n| --- | --- |\n| 精度 | 98.5% |\n"

	for _, preset := range []string{PresetZhPaper, PresetThesis, PresetCourseReport} {
		t.Run("preset_"+preset, func(t *testing.T) {
			output, err := ExportWithOptions(ctx, python, markdown, Options{Preset: preset})
			if err != nil {
				t.Fatalf("export preset %s: %v", preset, err)
			}
			const verifyPreset = `
from io import BytesIO
import sys
from docx import Document
from docx.oxml.ns import qn

preset = sys.argv[1]
doc = Document(BytesIO(sys.stdin.buffer.read()))
normal = doc.styles['Normal']
assert normal.paragraph_format.line_spacing == 1.5, normal.paragraph_format.line_spacing
assert normal.element.rPr.rFonts.get(qn('w:eastAsia')) == 'SimSun'
h1 = doc.styles['Heading 1']
assert h1.element.rPr.rFonts.get(qn('w:eastAsia')) == 'SimHei'
if preset == 'thesis':
    assert abs(doc.sections[0].left_margin.cm - 3.0) < 0.05
assert len(doc.tables) == 1
tbl_borders = doc.tables[0]._tbl.tblPr.find(qn('w:tblBorders'))
assert tbl_borders is not None
assert tbl_borders.find(qn('w:top')).get(qn('w:val')) == 'single'
assert tbl_borders.find(qn('w:bottom')).get(qn('w:val')) == 'single'
assert tbl_borders.find(qn('w:insideV')).get(qn('w:val')) == 'none'
footer_xml = doc.sections[0].footer._element.xml
assert 'PAGE' in footer_xml
`
			cmd := exec.CommandContext(ctx, python, "-I", "-B", "-c", verifyPreset, preset)
			cmd.Env = pythonEnvironment(os.Environ())
			cmd.Stdin = bytes.NewReader(output)
			if log, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("verify preset %s: %v\n%s", preset, err, log)
			}
		})
	}

	t.Run("template_placeholders_and_corrupt_rejection", func(t *testing.T) {
		tmpDir := t.TempDir()
		tplPath := filepath.Join(tmpDir, "school-template.docx")
		const makeTemplate = `
import sys
from docx import Document

doc = Document()
doc.sections[0].header.paragraphs[0].text = '某高校学位论文页眉 - {{title}}'
doc.sections[0].footer.paragraphs[0].text = '保密级别：公开'
p = doc.add_paragraph()
p.add_run('题')
p.add_run('目：{{')
p.add_run('title}}')
table = doc.add_table(rows=2, cols=2)
table.cell(0, 0).text = '作者'
table.cell(0, 1).text = '{{author}}'
table.cell(1, 0).text = '日期'
table.cell(1, 1).text = '{{date}}'
doc.add_paragraph('摘要：{{abstract}}')
doc.add_paragraph('{{body}}')
doc.save(sys.argv[1])
`
		mk := exec.CommandContext(ctx, python, "-I", "-B", "-c", makeTemplate, tplPath)
		mk.Env = pythonEnvironment(os.Environ())
		if log, err := mk.CombinedOutput(); err != nil {
			t.Fatalf("build template: %v\n%s", err, log)
		}

		output, err := ExportWithOptions(ctx, python, markdown, Options{
			Preset:       PresetThesis,
			TemplatePath: tplPath,
			Meta: Meta{
				Title:    "基于确定性校验的论文排版研究",
				Author:   "张明",
				Date:     "2026-11-29",
				Abstract: "本文验证学校模板占位映射。",
			},
		})
		if err != nil {
			t.Fatalf("export with template: %v", err)
		}

		const verifyTemplate = `
from io import BytesIO
import sys
from docx import Document

doc = Document(BytesIO(sys.stdin.buffer.read()))
assert '基于确定性校验的论文排版研究' in doc.sections[0].header.paragraphs[0].text
assert doc.sections[0].footer.paragraphs[0].text == '保密级别：公开'
texts = [p.text for p in doc.paragraphs]
assert any('题目：基于确定性校验的论文排版研究' in t for t in texts), texts
assert any('摘要：本文验证学校模板占位映射。' in t for t in texts), texts
assert any('研究正文标题' in t for t in texts), texts
assert not any('{{' in t for t in texts), texts
assert doc.tables[0].cell(0, 1).text == '张明'
assert doc.tables[0].cell(1, 1).text == '2026-11-29'
assert len(doc.tables) == 2
`
		check := exec.CommandContext(ctx, python, "-I", "-B", "-c", verifyTemplate)
		check.Env = pythonEnvironment(os.Environ())
		check.Stdin = bytes.NewReader(output)
		if log, err := check.CombinedOutput(); err != nil {
			t.Fatalf("verify template output: %v\n%s", err, log)
		}

		badTpl := filepath.Join(tmpDir, "corrupt.docx")
		if err := os.WriteFile(badTpl, []byte("not-a-valid-zip"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ExportWithOptions(ctx, python, markdown, Options{Preset: PresetThesis, TemplatePath: badTpl}); !errors.Is(err, ErrInvalidTemplate) {
			t.Fatalf("corrupt template error = %v, want ErrInvalidTemplate", err)
		}
	})
}
