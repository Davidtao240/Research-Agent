package workbench

import (
	"context"
	"database/sql"
)

const modelRunBudgetMessage = "该项目已达到单项目模型调用次数上限。请在项目管理中调高上限后继续。"

func migrateProjectModelRunBudget(tx *sql.Tx) error {
	if _, err := tx.Exec(`ALTER TABLE projects ADD COLUMN model_runs_used INTEGER NOT NULL DEFAULT 0 CHECK (model_runs_used >= 0)`); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT project_id FROM projects`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var projectIDs []string
	for rows.Next() {
		var projectID string
		if err := rows.Scan(&projectID); err != nil {
			return err
		}
		projectIDs = append(projectIDs, projectID)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	ctx := context.Background()
	for _, projectID := range projectIDs {
		used, err := estimateLegacyModelRuns(ctx, tx, projectID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE projects SET model_runs_used = ? WHERE project_id = ?`, used, projectID); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`PRAGMA user_version = 71`)
	return err
}

type projectBudgetQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func projectModelRunsUsed(ctx context.Context, db projectBudgetQuery, projectID string) (int, error) {
	var used int
	err := db.QueryRowContext(ctx, `SELECT model_runs_used FROM projects WHERE project_id = ?`, projectID).Scan(&used)
	return used, err
}

// checkProjectModelRunBudget provides early feedback. Only dispatch reserves a slot.
func checkProjectModelRunBudget(ctx context.Context, db projectBudgetQuery, projectID string) error {
	var available bool
	if err := db.QueryRowContext(ctx, `SELECT max_model_runs = 0 OR model_runs_used < max_model_runs
		FROM projects WHERE project_id = ?`, projectID).Scan(&available); err != nil {
		return err
	}
	if !available {
		return errModelRunBudgetExceeded
	}
	return nil
}

// Each invocation checks and increments in one SQLite statement, including on unlimited projects.
// The active row check also orders dispatch against a stop already committed by another request.
func (s *Store) recordModelDispatch(ctx context.Context, projectID, taskID, turnID string) error {
	const activeDispatch = `(EXISTS (SELECT 1 FROM tasks WHERE project_id = ? AND task_id = ? AND status = 'RUNNING')
		OR EXISTS (SELECT 1 FROM turns WHERE project_id = ? AND turn_id = ? AND status = 'RUNNING'))`
	res, err := s.db.ExecContext(ctx, `UPDATE projects SET model_runs_used = model_runs_used + 1
		WHERE project_id = ? AND (max_model_runs = 0 OR model_runs_used < max_model_runs) AND `+activeDispatch,
		projectID, projectID, taskID, projectID, turnID)
	if err != nil {
		return err
	}
	if updated, err := res.RowsAffected(); err != nil {
		return err
	} else if updated == 1 {
		return nil
	}
	var active bool
	if err := s.db.QueryRowContext(ctx, `SELECT `+activeDispatch,
		projectID, taskID, projectID, turnID).Scan(&active); err != nil {
		return err
	}
	if !active {
		return context.Canceled
	}
	return errModelRunBudgetExceeded
}
