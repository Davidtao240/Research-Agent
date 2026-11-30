package workbench

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"research-agent/internal/inference"
	"research-agent/internal/literature"
)

const projectsPath = "/api/v1/projects"

type HandlerConfig struct {
	ComputeNode                 *ComputeNode
	Model                       *inference.Client
	ConversationModelName       string
	ConversationReasoningEffort string
	WorkflowModelName           string
	WorkflowReasoningEffort     string
	WorkflowModelTemplates      string
	ReviewModelName             string
	ReviewReasoningEffort       string
	EditModelName               string
	EditReasoningEffort         string
	VisionModelName             string
	VisionReasoningEffort       string
	ImageModelName              string
	ImageModelQuality           string
	WordPython                  string
	ScriptPython                string
	SurveyPython                string
	SoftwarePDFFont             string
	LatexBin                    string
	WebPushPublicKey            string
	WebPushPrivateKey           string
	WebPushSubject              string
	WebPushHTTPClient           *http.Client
	DocxRenderer                string
	literature                  literatureSource
}

// NewHandler serves the API and files from a trusted web build directory.
func NewHandler(store *Store, webFS fs.FS, config HandlerConfig) http.Handler {
	mux := http.NewServeMux()
	editModel := snapshotModel(config.Model, config.EditModelName, config.EditReasoningEffort)
	reviewModel := snapshotModel(config.Model, config.ReviewModelName, config.ReviewReasoningEffort)
	var visionModel modelSnapshot
	if name := strings.TrimSpace(config.VisionModelName); name != "" {
		visionModel = snapshotModel(config.Model, name, config.VisionReasoningEffort)
	}
	var generationRole imageGenerationRole
	if name := strings.TrimSpace(config.ImageModelName); config.Model != nil && name != "" {
		quality := strings.TrimSpace(config.ImageModelQuality)
		if quality == "" {
			quality = "auto"
		}
		generationRole = imageGenerationRole{modelSnapshot: snapshotModel(config.Model, name, ""), quality: quality}
	}
	conversationOptions := configuredModelOptions(config.Model, alternateConversationModelID, config.ConversationModelName, config.ConversationReasoningEffort)
	workflowOptions := configuredModelOptions(config.Model, alternateWorkflowModelID, config.WorkflowModelName, config.WorkflowReasoningEffort)
	flowModels := configureWorkflowModels(workflowOptions, config.WorkflowModelTemplates)
	var connectionOptions []modelOption
	if config.Model != nil {
		connectionOptions = append(connectionOptions, conversationOptions...)
		connectionOptions = append(connectionOptions, workflowOptions[1:]...)
		connectionOptions = append(connectionOptions, modelOption{ID: "review", modelSnapshot: reviewModel}, modelOption{ID: "edit", modelSnapshot: editModel})
		if visionModel.Model != "" {
			connectionOptions = append(connectionOptions, modelOption{ID: visionModelID, modelSnapshot: visionModel})
		}
		if generationRole.Model != "" {
			connectionOptions = append(connectionOptions, modelOption{ID: imageGenerationModelID,
				ImageQuality: generationRole.quality, modelSnapshot: generationRole.modelSnapshot})
		}
	}
	registerModelConnection(mux, config, connectionOptions, flowModels)
	registerComputeNode(mux, config.ComputeNode)
	registerRemoteComparison(mux, store, config.ComputeNode)
	conversation{store: store, model: config.Model, editModel: editModel, workflowModels: flowModels, modelOptions: conversationOptions}.register(mux)
	projectDrafts{store: store, model: config.Model}.register(mux)
	researchTasks{store: store, model: config.Model, editModel: editModel}.register(mux)
	store.registerTaskQueue(mux)
	store.registerNotifications(mux)
	wp := webPush{
		store:      store,
		publicKey:  config.WebPushPublicKey,
		privateKey: config.WebPushPrivateKey,
		subject:    config.WebPushSubject,
	}
	wp.register(mux)
	if wp.vapidConfigured() || config.WebPushHTTPClient != nil {
		store.configureWebPush(webPushConfig{
			PublicKey:  config.WebPushPublicKey,
			PrivateKey: config.WebPushPrivateKey,
			Subject:    config.WebPushSubject,
			HTTPClient: config.WebPushHTTPClient,
		})
	}
	wordPython := strings.TrimSpace(config.WordPython)
	scriptPython := strings.TrimSpace(config.ScriptPython)
	softwarePDFFont := strings.TrimSpace(config.SoftwarePDFFont)
	latexBin := strings.TrimSpace(config.LatexBin)
	docxRenderer := strings.TrimSpace(config.DocxRenderer)
	scriptRuns{store: store, python: scriptPython}.register(mux)
	workflows{store: store, model: config.Model, models: flowModels,
		softwarePDFFont: softwarePDFFont, wordPython: wordPython}.register(mux)
	store.registerMaterials(mux)
	store.registerDocxPagination(mux, docxRenderer)
	imageReviews{store: store, model: config.Model, role: visionModel}.register(mux)
	imageGenerations{store: store, model: config.Model, role: generationRole}.register(mux)
	store.registerWorkspace(mux, softwarePDFFont)
	mux.HandleFunc("POST /api/v1/workspace-backup", store.handleWorkspaceBackup)
	mux.HandleFunc("/api/v1/workspace-backup", methodNotAllowed("POST"))
	mux.HandleFunc("POST /api/v1/workspace-restore", store.handleWorkspaceRestore)
	mux.HandleFunc("/api/v1/workspace-restore", methodNotAllowed("POST"))
	mux.HandleFunc("GET /api/v1/workspace-storage", store.handleWorkspaceStorage)
	mux.HandleFunc("/api/v1/workspace-storage", methodNotAllowed("GET, HEAD"))
	mux.HandleFunc("POST /api/v1/workspace-cache/clear", store.handleWorkspaceCacheClear)
	mux.HandleFunc("/api/v1/workspace-cache/clear", methodNotAllowed("POST"))
	registerWorkspaceComponents(mux, webFS, wordPython, softwarePDFFont, latexBin, scriptPython, docxRenderer)
	store.registerWord(mux, wordPython)
	store.registerLatex(mux, latexBin)
	store.registerPaperCheck(mux)
	store.registerSurveys(mux, resolveSurveyPython(config))
	store.registerQuestionnaires(mux)
	store.registerEngineeringPreview(mux)
	manuscriptReviews{store: store, model: config.Model, editModel: editModel, reviewModel: reviewModel}.register(mux)
	selectionEdits{store: store, model: config.Model, editModel: editModel}.register(mux)
	store.registerEditHistory(mux)
	findingRechecks{store: store, model: config.Model}.register(mux)
	source := config.literature
	if source == nil {
		source = literature.New()
	}
	literatureLibrary{store: store, source: source}.register(mux)
	mux.HandleFunc("GET /api/v1/templates", listProjectTemplates)
	mux.HandleFunc("/api/v1/templates", methodNotAllowed("GET, HEAD"))
	mux.HandleFunc("GET "+projectsPath, store.handleListProjects)
	mux.HandleFunc("POST "+projectsPath, store.handleCreateProject(config.Model, flowModels))
	mux.HandleFunc(projectsPath, methodNotAllowed("GET, HEAD, POST"))
	store.registerProjectArchiveAndDelete(mux)
	store.registerProjectMemory(mux)
	store.registerProjectEvents(mux)
	mux.HandleFunc("GET "+projectsPath+"/{id}", store.handleGetProject)
	mux.HandleFunc("PATCH "+projectsPath+"/{id}", store.handlePatchProject)
	mux.HandleFunc("DELETE "+projectsPath+"/{id}", store.handleDeleteProject)
	mux.HandleFunc(projectsPath+"/{id}", methodNotAllowed("GET, HEAD, PATCH, DELETE"))
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/api/v1/health", methodNotAllowed("GET, HEAD"))
	apiNotFound := func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "API route not found")
	}
	mux.HandleFunc("/api", apiNotFound)
	mux.HandleFunc("/api/", apiNotFound)
	if webFS != nil {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				methodNotAllowed("GET, HEAD")(w, r)
				return
			}
			name := strings.TrimPrefix(r.URL.Path, "/")
			if name == "" {
				name = "index.html"
			}
			if !fs.ValidPath(name) {
				http.NotFound(w, r)
				return
			}
			info, err := fs.Stat(webFS, name)
			if err != nil || !info.Mode().IsRegular() {
				http.NotFound(w, r)
				return
			}
			if name == "sw.js" {
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("Service-Worker-Allowed", "/")
			}
			http.ServeFileFS(w, r, webFS, name)
		})
	}

	protection := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		if !isLoopbackHost(r.Host) {
			writeError(w, http.StatusForbidden, "INVALID_HOST", "Only loopback hosts are allowed")
			return
		}
		if err := protection.Check(r); err != nil {
			writeError(w, http.StatusForbidden, "CROSS_ORIGIN", "Cross-origin request denied")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func isLoopbackHost(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.EqualFold(host, "localhost") || net.ParseIP(strings.Trim(host, "[]")).IsLoopback()
}

type createProjectResponse struct {
	Project
	WorkflowRun *WorkflowRun `json:"workflowRun,omitempty"`
}

func (s *Store) handleCreateProject(model *inference.Client, models workflowModels) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var input createProjectInput
		if !readJSON(w, r, &input, 6*maxPaperOutlineBytes+(8<<10)) {
			return
		}
		if !validRequestID(input.RequestID) {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "requestId must be nonblank, at most 128 bytes, and contain no control characters")
			return
		}
		input.Title = strings.TrimSpace(input.Title)
		if !validProjectTitle(input.Title) {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "研究题目须为 1 至 200 个字符，且不能包含空字符。")
			return
		}
		if !validProjectTemplate(input.TemplateID) {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "Unknown project template")
			return
		}
		if input.StartMode != "" {
			switch input.StartMode {
			case projectStartSaveOnly, projectStartCollaborate:
			case projectStartWorkflow:
				if projectWorkflowKey(input.TemplateID) == "" {
					writeError(w, http.StatusBadRequest, "INVALID_INPUT", "只有工作流模板支持创建后立即启动工作流。")
					return
				}
			default:
				writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请选择受支持的建项起始方式。")
				return
			}
		}
		if input.WorkflowOptions != nil {
			if input.StartMode != projectStartWorkflow {
				writeError(w, http.StatusBadRequest, "INVALID_INPUT", "仅在选择创建后立即启动工作流时才可设置工作流启动参数。")
				return
			}
			if input.WorkflowOptions.ModelID != "" &&
				input.WorkflowOptions.ModelID != defaultModelID &&
				input.WorkflowOptions.ModelID != alternateWorkflowModelID {
				writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请选择启动本轮工作流所用的模型。")
				return
			}
		}

		project, run, created, err := s.createProjectWithWorkflow(r.Context(), input, model != nil, models)
		if errors.Is(err, errRequestConflict) {
			writeError(w, http.StatusConflict, "REQUEST_ID_CONFLICT", errRequestConflict.Error())
			return
		}
		if err != nil {
			if input.StartMode == projectStartWorkflow {
				writeWorkflowError(w, "create project", err)
				return
			}
			writeStoreError(w, "create project", err)
			return
		}
		// A replay can return the stored run even when its original model connection is unavailable.
		if run != nil && run.Status == taskQueued && model != nil &&
			(run.modelConnection == "" || run.modelConnection == model.ConnectionFingerprint()) {
			s.kickTaskQueue(project.ProjectID, model)
		}
		resp := createProjectResponse{Project: project, WorkflowRun: run}
		if created {
			w.Header().Set("Location", projectsPath+"/"+project.ProjectID)
			writeJSON(w, http.StatusCreated, resp)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Store) handleGetProject(w http.ResponseWriter, r *http.Request) {
	project, err := s.getProject(r.Context(), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Project not found")
		return
	}
	if err != nil {
		writeStoreError(w, "get project", err)
		return
	}
	writeJSON(w, http.StatusOK, project)
}

type projectPage struct {
	Items      []Project `json:"items"`
	NextCursor string    `json:"nextCursor,omitempty"`
}

func (s *Store) handleListProjects(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "Invalid query parameters")
		return
	}
	limit := 50
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "limit must be an integer between 1 and 100")
			return
		}
	}
	cursor, ok := decodeProjectCursor(query.Get("cursor"))
	if !ok {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "Invalid project cursor")
		return
	}
	status := projectReady
	if query.Has("status") {
		status = query.Get("status")
		if status != projectReady && status != projectArchived {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "项目状态必须是 READY 或 ARCHIVED。")
			return
		}
	}
	search := strings.TrimSpace(query.Get("q"))
	if !utf8.ValidString(search) || strings.ContainsRune(search, 0) {
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", "搜索词必须是有效文本，且不能包含空字符。")
		return
	}
	projects, err := s.listProjects(r.Context(), cursor, limit+1, status, search)
	if err != nil {
		writeStoreError(w, "list projects", err)
		return
	}
	page := projectPage{Items: projects}
	if len(projects) > limit {
		last := projects[limit-1]
		page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(last.CreatedAt + "/" + last.ProjectID))
		page.Items = projects[:limit]
	}
	writeJSON(w, http.StatusOK, page)
}

func decodeProjectCursor(value string) (projectCursor, bool) {
	if value == "" {
		return projectCursor{}, true
	}
	if len(value) > 256 {
		return projectCursor{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return projectCursor{}, false
	}
	createdAt, id, ok := strings.Cut(string(data), "/")
	if !ok || id == "" {
		return projectCursor{}, false
	}
	_, err = time.Parse(createdAtLayout, createdAt)
	return projectCursor{createdAt: createdAt, projectID: id}, err == nil
}

func methodNotAllowed(allow string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", allow)
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed")
	}
}

func validRequestID(value string) bool {
	return strings.TrimSpace(value) != "" && len(value) <= 128 && !strings.ContainsFunc(value, unicode.IsControl)
}

func readJSON(w http.ResponseWriter, r *http.Request, input any, limit int64) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be application/json")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(input); err != nil {
		writeBodyError(w, err)
		return false
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		writeBodyError(w, err)
		return false
	}
	return true
}

func writeBodyError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Request body is too large")
		return
	}
	writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提交一个 JSON 对象。")
}

func writeStoreError(w http.ResponseWriter, operation string, err error) {
	log.Printf("%s: %v", operation, err)
	writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "Could not complete the request")
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, struct {
		Error apiError `json:"error"`
	}{Error: apiError{Code: code, Message: message}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
