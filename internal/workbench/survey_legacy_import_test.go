package workbench

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"research-agent/internal/survey"
)

func buildLegacySurveyStubExecutable(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := `package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	// Verify isolated no-bytecode flags -I and -B are passed before -c.
	hasI, hasB := false, false
	var posArgs []string
	for i := 1; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "-I":
			hasI = true
		case "-B":
			hasB = true
		case "-X":
			i++
		case "-c":
			i++
			if i+1 < len(os.Args) {
				posArgs = os.Args[i+1:]
			}
			i = len(os.Args)
		}
	}
	if !hasI || !hasB {
		fmt.Fprintln(os.Stderr, "missing -I or -B isolation flags")
		os.Exit(2)
	}
	if len(posArgs) < 3 {
		fmt.Fprintln(os.Stderr, "missing converter args")
		os.Exit(2)
	}
	mode, inputPath, ext := posArgs[0], posArgs[1], strings.ToLower(posArgs[2])
	sheet := ""
	if len(posArgs) > 3 {
		sheet = posArgs[3]
	}
	raw, err := os.ReadFile(inputPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	content := strings.TrimSpace(string(raw))
	if content == "MISSING_LIB" {
		if ext == ".xls" {
			fmt.Fprintln(os.Stderr, "CAPABILITY_MISSING:xlrd")
		} else {
			fmt.Fprintln(os.Stderr, "CAPABILITY_MISSING:pyreadstat")
		}
		os.Exit(3)
	}
	if content == "CORRUPT" {
		fmt.Fprintln(os.Stderr, "invalid binary payload")
		os.Exit(1)
	}
	if mode == "sheets" {
		fmt.Fprint(os.Stdout, "[\"主表\",\"补充表\"]")
		return
	}
	if ext == ".xls" && sheet == "补充表" {
		fmt.Fprint(os.Stdout, "id,score\n1,5\n2,4\n")
		return
	}
	fmt.Fprint(os.Stdout, "id,city,score\n1,北京,5\n2,上海,4\n3,北京,3\n")
}
`
	srcPath := filepath.Join(dir, "stub.go")
	if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	binName := "fake-python"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(dir, binName)
	cmd := exec.Command("go", "build", "-o", binPath, srcPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build legacy survey stub: %v\n%s", err, out)
	}
	return binPath
}

func TestSurveyLegacyImportXLSAndSAVCapabilityAndConversion(t *testing.T) {
	ctx := t.Context()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	project, _, err := store.createProject(ctx, createProjectInput{
		RequestID: "legacy-survey-proj", Title: "旧版问卷格式导入测试", TemplateID: "freeform",
	})
	if err != nil {
		t.Fatal(err)
	}

	xlsValid, _, err := store.saveMaterial(ctx, project.ProjectID, "responses.xls", strings.NewReader("FAKE_XLS_DATA"))
	if err != nil {
		t.Fatal(err)
	}
	savValid, _, err := store.saveMaterial(ctx, project.ProjectID, "responses.sav", strings.NewReader("FAKE_SAV_DATA"))
	if err != nil {
		t.Fatal(err)
	}
	xlsMissingLib, _, err := store.saveMaterial(ctx, project.ProjectID, "missing_xlrd.xls", strings.NewReader("MISSING_LIB"))
	if err != nil {
		t.Fatal(err)
	}
	savMissingLib, _, err := store.saveMaterial(ctx, project.ProjectID, "missing_sav.sav", strings.NewReader("MISSING_LIB"))
	if err != nil {
		t.Fatal(err)
	}
	savCorrupt, _, err := store.saveMaterial(ctx, project.ProjectID, "broken.sav", strings.NewReader("CORRUPT"))
	if err != nil {
		t.Fatal(err)
	}

	call := func(h http.Handler, method, target, body string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, "http://127.0.0.1"+target, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != wantStatus {
			t.Fatalf("%s %s: got %d want %d: %s", method, target, res.Code, wantStatus, res.Body)
		}
		return res
	}

	base := projectsPath + "/" + project.ProjectID
	surveysURL := base + "/surveys"

	// 1. Without RESEARCH_SURVEY_PYTHON or RESEARCH_SCRIPT_PYTHON, returns 503 CAPABILITY_MISSING.
	unconfigured := NewHandler(store, nil, HandlerConfig{})
	for _, tc := range []struct {
		name       string
		materialID string
		wantHint   string
	}{
		{"xls_unconfigured", xlsValid.MaterialID, "xlrd"},
		{"sav_unconfigured", savValid.MaterialID, "pyreadstat"},
	} {
		res := call(unconfigured, http.MethodPost, surveysURL,
			fmt.Sprintf(`{"requestId":"%s","materialId":%q,"options":{}}`, tc.name, tc.materialID),
			http.StatusServiceUnavailable)
		if !strings.Contains(res.Body.String(), `"code":"CAPABILITY_MISSING"`) || !strings.Contains(res.Body.String(), tc.wantHint) {
			t.Fatalf("%s: unexpected 503 payload: %s", tc.name, res.Body)
		}
	}
	resSheetsUnconf := call(unconfigured, http.MethodGet, base+"/materials/"+xlsValid.MaterialID+"/survey-sheets", "", http.StatusServiceUnavailable)
	if !strings.Contains(resSheetsUnconf.Body.String(), `"code":"CAPABILITY_MISSING"`) {
		t.Fatalf("expected CAPABILITY_MISSING for xls sheets: %s", resSheetsUnconf.Body)
	}

	// 2. Nonexistent Python interpreter path also degrades cleanly to 503 CAPABILITY_MISSING.
	badInterp := NewHandler(store, nil, HandlerConfig{SurveyPython: filepath.Join(t.TempDir(), "missing-python-bin")})
	resMissingBin := call(badInterp, http.MethodPost, surveysURL,
		fmt.Sprintf(`{"requestId":"bad-bin","materialId":%q,"options":{}}`, xlsValid.MaterialID),
		http.StatusServiceUnavailable)
	if !strings.Contains(resMissingBin.Body.String(), `"code":"CAPABILITY_MISSING"`) {
		t.Fatalf("expected CAPABILITY_MISSING for missing interpreter: %s", resMissingBin.Body)
	}

	// 3. Configured converter (via ScriptPython fallback) succeeds for .xls sheets, .xls convert, .sav convert,
	//    and returns 503 CAPABILITY_MISSING when xlrd/pyreadstat is absent or 422 on corrupt files.
	stubBin := buildLegacySurveyStubExecutable(t)
	configured := NewHandler(store, nil, HandlerConfig{ScriptPython: stubBin})

	sheetsRes := call(configured, http.MethodGet, base+"/materials/"+xlsValid.MaterialID+"/survey-sheets", "", http.StatusOK)
	var sheetsBody struct {
		Sheets []string `json:"sheets"`
	}
	if err := json.Unmarshal(sheetsRes.Body.Bytes(), &sheetsBody); err != nil || len(sheetsBody.Sheets) != 2 || sheetsBody.Sheets[1] != "补充表" {
		t.Fatalf("unexpected xls sheets response: %s (%v)", sheetsRes.Body, err)
	}

	xlsRes := call(configured, http.MethodPost, surveysURL,
		fmt.Sprintf(`{"requestId":"xls-run-1","materialId":%q,"options":{"sheet":"补充表"}}`, xlsValid.MaterialID),
		http.StatusCreated)
	var xlsRun struct {
		AnalysisID string        `json:"analysisId"`
		Total      int           `json:"total"`
		Valid      int           `json:"valid"`
		Report     survey.Report `json:"report"`
	}
	if err := json.Unmarshal(xlsRes.Body.Bytes(), &xlsRun); err != nil || xlsRun.Total != 2 || xlsRun.Valid != 2 || len(xlsRun.Report.Columns) != 2 {
		t.Fatalf("unexpected xls survey run: %+v (%v)", xlsRun, err)
	}

	savRes := call(configured, http.MethodPost, surveysURL,
		fmt.Sprintf(`{"requestId":"sav-run-1","materialId":%q,"options":{}}`, savValid.MaterialID),
		http.StatusCreated)
	var savRun struct {
		AnalysisID string        `json:"analysisId"`
		Total      int           `json:"total"`
		Valid      int           `json:"valid"`
		Report     survey.Report `json:"report"`
	}
	if err := json.Unmarshal(savRes.Body.Bytes(), &savRun); err != nil || savRun.Total != 3 || savRun.Valid != 3 || len(savRun.Report.Columns) != 3 {
		t.Fatalf("unexpected sav survey run: %+v (%v)", savRun, err)
	}

	// Missing xlrd / pyreadstat inside Python environment -> 503 CAPABILITY_MISSING.
	resNoXlrd := call(configured, http.MethodPost, surveysURL,
		fmt.Sprintf(`{"requestId":"no-xlrd","materialId":%q,"options":{}}`, xlsMissingLib.MaterialID),
		http.StatusServiceUnavailable)
	if !strings.Contains(resNoXlrd.Body.String(), `"code":"CAPABILITY_MISSING"`) || !strings.Contains(resNoXlrd.Body.String(), "pip install xlrd") {
		t.Fatalf("unexpected missing xlrd error: %s", resNoXlrd.Body)
	}
	resNoSav := call(configured, http.MethodPost, surveysURL,
		fmt.Sprintf(`{"requestId":"no-sav","materialId":%q,"options":{}}`, savMissingLib.MaterialID),
		http.StatusServiceUnavailable)
	if !strings.Contains(resNoSav.Body.String(), `"code":"CAPABILITY_MISSING"`) || !strings.Contains(resNoSav.Body.String(), "pip install pyreadstat") {
		t.Fatalf("unexpected missing pyreadstat error: %s", resNoSav.Body)
	}

	// Corrupt .sav file -> 422 SURVEY_INVALID.
	resCorrupt := call(configured, http.MethodPost, surveysURL,
		fmt.Sprintf(`{"requestId":"corrupt-sav","materialId":%q,"options":{}}`, savCorrupt.MaterialID),
		http.StatusUnprocessableEntity)
	if !strings.Contains(resCorrupt.Body.String(), `"code":"SURVEY_INVALID"`) {
		t.Fatalf("unexpected corrupt sav error: %s", resCorrupt.Body)
	}

	// SAV rejects non-empty sheet option with 422.
	resSavSheet := call(configured, http.MethodPost, surveysURL,
		fmt.Sprintf(`{"requestId":"sav-sheet","materialId":%q,"options":{"sheet":"Sheet1"}}`, savValid.MaterialID),
		http.StatusUnprocessableEntity)
	if !bytes.Contains(resSavSheet.Body.Bytes(), []byte("SURVEY_INVALID")) {
		t.Fatalf("expected SURVEY_INVALID when sheet provided for sav: %s", resSavSheet.Body)
	}
}
