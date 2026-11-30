package workbench

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const remoteComparisonSchema = `
	CREATE TABLE remote_comparisons (
		project_id TEXT NOT NULL,
		task_id TEXT NOT NULL,
		job_id TEXT NOT NULL UNIQUE,
		node_digest TEXT NOT NULL,
		input_sha256 TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'RUNNING', 'SUCCEEDED', 'FAILED', 'INTERRUPTED')),
		started_at TEXT NOT NULL DEFAULT '',
		finished_at TEXT NOT NULL DEFAULT '',
		result_sha256 TEXT NOT NULL DEFAULT '',
		result_json TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (project_id, task_id),
		FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, task_id) ON DELETE CASCADE
	);
	PRAGMA user_version = 61;
`

const remoteComparisonStopSchema = `
	ALTER TABLE remote_comparisons RENAME TO previous_remote_comparisons;
	CREATE TABLE remote_comparisons (
		project_id TEXT NOT NULL,
		task_id TEXT NOT NULL,
		job_id TEXT NOT NULL UNIQUE,
		node_digest TEXT NOT NULL,
		input_sha256 TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'RUNNING', 'CANCELLING', 'CANCELLED', 'SUCCEEDED', 'FAILED', 'INTERRUPTED')),
		started_at TEXT NOT NULL DEFAULT '',
		finished_at TEXT NOT NULL DEFAULT '',
		result_sha256 TEXT NOT NULL DEFAULT '',
		result_json TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (project_id, task_id),
		FOREIGN KEY (project_id, task_id) REFERENCES tasks (project_id, task_id) ON DELETE CASCADE
	);
	INSERT INTO remote_comparisons SELECT * FROM previous_remote_comparisons;
	DROP TABLE previous_remote_comparisons;
	PRAGMA user_version = 62;
`

const remotePending = "PENDING"

func remoteJobActive(status string) bool {
	return status == remotePending || status == taskRunning || status == taskCancelling
}

var errRemoteResponse = errors.New("invalid remote comparison response")
var errRemoteMissing = errors.New("remote comparison not yet recorded")

type remoteComparison struct {
	computeJob
	nodeDigest string
	result     string
	scatter    remoteScatter
}

func readRemoteComparison(ctx context.Context, db workspaceQuery, projectID, taskID string) (remoteComparison, error) {
	var job remoteComparison
	err := db.QueryRowContext(ctx, `SELECT job_id, node_digest, input_sha256, status, started_at, finished_at, result_sha256, result_json,
		scatter_size, scatter_sha256, scatter_svg <> ''
		FROM remote_comparisons WHERE project_id = ? AND task_id = ?`, projectID, taskID).Scan(&job.JobID, &job.nodeDigest,
		&job.InputSHA256, &job.Status, &job.StartedAt, &job.FinishedAt, &job.ResultSHA256, &job.result,
		&job.scatter.Size, &job.scatter.SHA256, &job.scatter.Retrieved)
	return job, err
}

func (node *ComputeNode) identity() string {
	return computeDigest([]byte(node.base.JoinPath("api", "v1", "capabilities").String()))
}

func (node *ComputeNode) jobRequest(ctx context.Context, method, id, suffix, digest, source string) ([]byte, http.Header, error) {
	if !validComputeJobID(id) {
		return nil, nil, errRemoteResponse
	}
	endpoint := node.base.JoinPath("api", "v1", "jobs", id, suffix)
	var input io.Reader
	if method == http.MethodPut {
		input = strings.NewReader(source)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), input)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+node.token)
	req.Header.Set("Accept", "application/json")
	if input != nil {
		req.Header.Set("Content-Type", "text/csv")
		req.Header.Set("Prefer", "respond-async")
	}
	if method != http.MethodGet {
		req.Header.Set("X-Input-SHA256", digest)
	}
	res, err := node.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound && method == http.MethodGet {
		if suffix != "" {
			return nil, nil, errRemoteMissing
		}
		var problem struct{ Error apiError }
		body, err := io.ReadAll(io.LimitReader(res.Body, 8193))
		if err == nil && len(body) <= 8192 && json.Unmarshal(body, &problem) == nil && problem.Error.Code == "JOB_NOT_FOUND" {
			return nil, nil, errRemoteMissing
		}
		return nil, nil, errRemoteResponse
	}
	if res.StatusCode != http.StatusOK && (method != http.MethodPut || (res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusAccepted)) {
		return nil, nil, errRemoteResponse
	}
	maxResponse := 8 << 10
	if suffix == "artifacts/"+computeScatterName {
		maxResponse = maxComputeScatterBytes
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, int64(maxResponse)+1))
	if err != nil || len(body) > maxResponse {
		return nil, nil, errRemoteResponse
	}
	return body, res.Header, nil
}

func (node *ComputeNode) reconcileJob(ctx context.Context, old remoteComparison, method, source string) (computeJob, error) {
	suffix := ""
	if method == http.MethodPost {
		suffix = "cancel"
	}
	body, _, err := node.jobRequest(ctx, method, old.JobID, suffix, old.InputSHA256, source)
	if err != nil {
		return computeJob{}, err
	}
	var job computeJob
	if json.Unmarshal(body, &job) != nil || job.JobID != old.JobID || job.InputSHA256 != old.InputSHA256 {
		return computeJob{}, errRemoteResponse
	}
	if job.Status != taskCancelled || job.StartedAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, job.StartedAt); err != nil {
			return computeJob{}, errRemoteResponse
		}
	}
	switch job.Status {
	case taskRunning, taskCancelling:
		if job.FinishedAt != "" || job.ResultSHA256 != "" {
			return computeJob{}, errRemoteResponse
		}
	case taskSucceeded, taskFailed, taskInterrupted, taskCancelled:
		if _, err := time.Parse(time.RFC3339Nano, job.FinishedAt); err != nil {
			return computeJob{}, errRemoteResponse
		}
		if job.Status == taskSucceeded {
			if !validObjectDigest(job.ResultSHA256) {
				return computeJob{}, errRemoteResponse
			}
		} else if job.ResultSHA256 != "" {
			return computeJob{}, errRemoteResponse
		}
	default:
		return computeJob{}, errRemoteResponse
	}
	job.Message = ""
	return job, nil
}

func (node *ComputeNode) fetchComparisonReport(ctx context.Context, job computeJob, expected experimentMetrics) (string, error) {
	result, headers, err := node.jobRequest(ctx, http.MethodGet, job.JobID, "result", "", "")
	if err != nil {
		return "", err
	}
	var report computeJobResult
	if headers.Get("X-Result-SHA256") != job.ResultSHA256 || computeDigest(result) != job.ResultSHA256 ||
		json.Unmarshal(result, &report) != nil || report.Method != experimentComparisonMethod || report.InputSHA256 != job.InputSHA256 ||
		report.Metrics != expected {
		return "", errRemoteResponse
	}
	return string(result), nil
}

func registerRemoteComparison(mux *http.ServeMux, store *Store, node *ComputeNode) {
	path := projectsPath + "/{id}/tasks/{taskId}/remote-comparison"
	mux.HandleFunc("GET "+path, store.remoteComparisonHandler(node, "snapshot"))
	mux.HandleFunc("GET "+path+"/result", store.remoteComparisonHandler(node, "result"))
	mux.HandleFunc("POST "+path+"/result/workspace", store.remoteComparisonHandler(node, "workspace"))
	mux.HandleFunc("POST "+path+"/submit", store.remoteComparisonHandler(node, "submit"))
	mux.HandleFunc("POST "+path+"/refresh", store.remoteComparisonHandler(node, "refresh"))
	mux.HandleFunc("POST "+path+"/cancel", store.remoteComparisonHandler(node, "cancel"))
	mux.HandleFunc("POST "+path+"/retrieve", store.remoteComparisonHandler(node, "retrieve"))
	mux.HandleFunc("POST "+path+"/artifacts", store.remoteComparisonHandler(node, "artifacts"))
	mux.HandleFunc("POST "+path+"/retrieve-scatter", store.remoteComparisonHandler(node, "retrieve-scatter"))
	mux.HandleFunc("GET "+path+"/scatter", store.remoteComparisonHandler(node, "scatter"))
	mux.HandleFunc("POST "+path+"/scatter/material", store.remoteComparisonHandler(node, "scatter-material"))
}

func (s *Store) remoteComparisonHandler(node *ComputeNode, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, projectID, taskID := r.Context(), r.PathValue("id"), r.PathValue("taskId")
		if action == "submit" && node != nil {
			key := [2]string{projectID, taskID}
			if _, busy := node.activeSubmissions.LoadOrStore(key, struct{}{}); busy {
				writeError(w, http.StatusConflict, "COMPUTE_SUBMISSION_IN_PROGRESS", "正在提交此作业，请稍后查询状态。")
				return
			}
			defer node.activeSubmissions.Delete(key)
		}
		report, err := readExperimentReport(ctx, s.db, projectID, taskID)
		if err != nil {
			writeExperimentEvidenceError(w, err)
			return
		}
		job, err := readRemoteComparison(ctx, s.db, projectID, taskID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			writeStoreError(w, "read remote comparison", err)
			return
		}
		if action == "snapshot" {
			writeRemoteComparison(w, node, job)
			return
		}
		if action == "scatter" || action == "scatter-material" {
			if job.Status != taskSucceeded || !job.scatter.Retrieved || job.InputSHA256 != report.Input.SHA256 {
				writeError(w, http.StatusNotFound, "RESULT_NOT_FOUND", "没有通过校验的远程散点图。")
				return
			}
			s.serveRemoteScatter(w, r, job, action == "scatter-material")
			return
		}
		if action == "result" || action == "workspace" {
			if job.Status != taskSucceeded || job.result == "" || job.InputSHA256 != report.Input.SHA256 || computeDigest([]byte(job.result)) != job.ResultSHA256 {
				writeError(w, http.StatusNotFound, "RESULT_NOT_FOUND", "没有通过校验的远程计算结果。")
				return
			}
			if action == "workspace" {
				file, err := s.saveComparisonArtifact(ctx, projectID, "experiments/"+taskID+"/remote-comparison.json", job.result)
				writeComparisonArtifactSave(w, file, err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Disposition", `attachment; filename="paired-comparison.json"`)
			w.Header().Set("X-Result-SHA256", job.ResultSHA256)
			_, _ = io.WriteString(w, job.result)
			return
		}
		var input *struct{}
		if !readJSON(w, r, &input, 1024) {
			return
		}
		if input == nil {
			writeError(w, http.StatusBadRequest, "INVALID_INPUT", "请提交空 JSON 对象。")
			return
		}
		if action == "retrieve" || action == "artifacts" || action == "retrieve-scatter" {
			if job.Status != taskSucceeded {
				writeError(w, http.StatusConflict, "RESULT_NOT_READY", "请先查询并确认远程作业已完成。")
				return
			}
			if action == "retrieve-scatter" && job.scatter.Size == 0 {
				writeError(w, http.StatusConflict, "SCATTER_NOT_LISTED", "请先查看远程成果清单。")
				return
			}
			if (action == "retrieve" && job.result != "") || (action == "retrieve-scatter" && job.scatter.Retrieved) {
				writeRemoteComparison(w, node, job)
				return
			}
		} else if job.JobID != "" && !remoteJobActive(job.Status) {
			writeRemoteComparison(w, node, job)
			return
		}
		if node == nil {
			writeError(w, http.StatusServiceUnavailable, "COMPUTE_NODE_UNAVAILABLE", "请先在服务端配置计算节点。")
			return
		}
		newReservation := false
		if job.JobID == "" {
			if action != "submit" {
				writeRemoteComparison(w, node, job)
				return
			}
			var identifier [16]byte
			rand.Read(identifier[:])
			jobID := hex.EncodeToString(identifier[:])
			if _, err := s.db.ExecContext(ctx, `INSERT INTO remote_comparisons (project_id, task_id, job_id, node_digest, input_sha256)
				VALUES (?, ?, ?, ?, ?) ON CONFLICT(project_id, task_id) DO NOTHING`, projectID, taskID,
				jobID, node.identity(), report.Input.SHA256); err != nil {
				writeStoreError(w, "reserve remote comparison", err)
				return
			}
			job, err = readRemoteComparison(ctx, s.db, projectID, taskID)
			if err != nil {
				writeStoreError(w, "read reserved comparison", err)
				return
			}
			newReservation = job.JobID == jobID
		}
		if job.nodeDigest != node.identity() || job.InputSHA256 != report.Input.SHA256 {
			writeError(w, http.StatusConflict, "COMPUTE_NODE_CHANGED", "请恢复提交时的计算节点配置，再查询原作业。")
			return
		}
		if action == "retrieve" {
			s.retrieveRemoteComparison(w, r, node, job, report.Metrics)
			return
		}
		if action == "artifacts" || action == "retrieve-scatter" {
			s.updateRemoteScatter(w, r, node, job, report, action)
			return
		}
		method := http.MethodGet
		if action == "cancel" {
			if _, err := s.db.ExecContext(ctx, `UPDATE remote_comparisons SET status = 'CANCELLING'
				WHERE project_id = ? AND task_id = ? AND status IN ('PENDING', 'RUNNING')`, projectID, taskID); err != nil {
				writeStoreError(w, "record remote stop", err)
				return
			}
			method = http.MethodPost
		}
		nodeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		var updated computeJob
		if !newReservation || action != "submit" {
			updated, err = node.reconcileJob(nodeCtx, job, method, "")
		}
		if action == "submit" && job.Status == remotePending && (newReservation || errors.Is(err, errRemoteMissing)) {
			current, readErr := readRemoteComparison(ctx, s.db, projectID, taskID)
			if readErr != nil {
				writeStoreError(w, "read comparison before submission", readErr)
				return
			}
			if current.Status != remotePending {
				writeRemoteComparison(w, node, current)
				return
			}
			source, readErr := s.readExperimentSource(ctx, projectID, report.Input)
			if readErr != nil {
				writeExperimentEvidenceError(w, errExperimentEvidence)
				return
			}
			updated, err = node.reconcileJob(nodeCtx, job, http.MethodPut, source)
		}
		if (err != nil && action == "cancel") || (errors.Is(err, errRemoteMissing) && (job.Status == remotePending || job.Status == taskCancelling)) {
			current, err2 := readRemoteComparison(ctx, s.db, projectID, taskID)
			if err2 != nil {
				writeStoreError(w, "read unconfirmed remote comparison", err2)
				return
			}
			nodeMissing := errors.Is(err, errRemoteMissing) && current.Status == remotePending
			writeRemoteComparisonState(w, node, current, nodeMissing)
			return
		}
		if err != nil {
			writeError(w, http.StatusBadGateway, "COMPUTE_JOB_UNCONFIRMED", "暂时无法核对节点回执，请刷新原作业状态。")
			return
		}
		saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), taskDBLimit)
		defer stop()
		if _, err := s.db.ExecContext(saveCtx, `UPDATE remote_comparisons SET status = ?, started_at = ?, finished_at = ?, result_sha256 = ?
			WHERE project_id = ? AND task_id = ? AND job_id = ? AND status IN ('PENDING', 'RUNNING', 'CANCELLING')
			AND (status <> 'CANCELLING' OR ? <> 'RUNNING')`, updated.Status, updated.StartedAt,
			updated.FinishedAt, updated.ResultSHA256, projectID, taskID, job.JobID, updated.Status); err != nil {
			writeStoreError(w, "save remote comparison", err)
			return
		}
		job, err = readRemoteComparison(saveCtx, s.db, projectID, taskID)
		if err != nil {
			writeStoreError(w, "read updated comparison", err)
			return
		}
		writeRemoteComparison(w, node, job)
	}
}

func (s *Store) retrieveRemoteComparison(w http.ResponseWriter, r *http.Request, node *ComputeNode, job remoteComparison, expected experimentMetrics) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	result, err := node.fetchComparisonReport(ctx, job.computeJob, expected)
	if err != nil {
		writeError(w, http.StatusBadGateway, "COMPUTE_RESULT_UNVERIFIED", "暂时无法取回或校验报告。可重试取回。")
		return
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE remote_comparisons SET result_json = ?
		WHERE project_id = ? AND task_id = ? AND job_id = ? AND result_sha256 = ? AND status = 'SUCCEEDED'`,
		result, r.PathValue("id"), r.PathValue("taskId"), job.JobID, job.ResultSHA256); err != nil {
		writeStoreError(w, "save remote comparison report", err)
		return
	}
	job.result = result
	writeRemoteComparison(w, node, job)
}

func writeRemoteComparison(w http.ResponseWriter, node *ComputeNode, job remoteComparison) {
	writeRemoteComparisonState(w, node, job, false)
}

func writeRemoteComparisonState(w http.ResponseWriter, node *ComputeNode, job remoteComparison, nodeMissing bool) {
	var receipt *computeJob
	if job.JobID != "" {
		receipt = &job.computeJob
	}
	var scatter *remoteScatter
	if job.scatter.Size != 0 {
		scatter = &job.scatter
	}
	writeJSON(w, http.StatusOK, struct {
		Configured      bool           `json:"configured"`
		Job             *computeJob    `json:"job,omitempty"`
		ReportRetrieved bool           `json:"reportRetrieved"`
		Scatter         *remoteScatter `json:"scatter,omitempty"`
		NodeMissing     bool           `json:"nodeMissing,omitempty"`
	}{node != nil, receipt, job.result != "", scatter, nodeMissing})
}
