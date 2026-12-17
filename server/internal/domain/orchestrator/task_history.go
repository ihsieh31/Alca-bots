package orchestrator

import "context"

// TaskBatchSummary excludes instructions, individual tasks and child runs.
type TaskBatchSummary struct {
	ID          string `json:"id"`
	ParentRunID string `json:"parent_run_id"`
	Ready       bool   `json:"ready"`
	Consumed    bool   `json:"consumed"`
	Pending     int    `json:"pending"`
	Succeeded   int    `json:"succeeded"`
	Failed      int    `json:"failed"`
	Cancelled   int    `json:"cancelled"`
}

type TaskBatchHistory struct {
	Items    []TaskBatchSummary `json:"items"`
	HasOlder bool               `json:"has_older"`
}

// RecentTaskBatches uses insertion order (SQLite rowid) rather than random ids.
// Scope both the batch and parent by owner. Only aggregate selected batches.
func (c *Collaboration) RecentTaskBatches(ctx context.Context, owner, room string) (TaskBatchHistory, error) {
	if owner == "" || room == "" {
		return TaskBatchHistory{}, ErrNotFound
	}
	rows, err := c.repo.db.Read(ctx).QueryContext(ctx, `
 WITH recent AS (
  SELECT b.rowid AS ordinal,b.id,b.parent_run_id,b.ready_at,b.consumed_at
  FROM orchestrator_task_batches b JOIN orchestrator_runs r
  ON r.owner_user_id=b.owner_user_id AND r.id=b.parent_run_id
  WHERE b.owner_user_id=? AND r.room_id=?
  ORDER BY b.rowid DESC LIMIT 51
 )
 SELECT b.id,b.parent_run_id,b.ready_at IS NOT NULL,b.consumed_at IS NOT NULL,
 COUNT(CASE WHEN t.state IN ('queued','running') THEN 1 END),
 COUNT(CASE WHEN t.state='completed' THEN 1 END),
 COUNT(CASE WHEN t.state='failed' THEN 1 END),
 COUNT(CASE WHEN t.state='cancelled' THEN 1 END)
 FROM recent b LEFT JOIN orchestrator_tasks t ON t.owner_user_id=? AND t.batch_id=b.id
 GROUP BY b.ordinal,b.id,b.parent_run_id,b.ready_at,b.consumed_at ORDER BY b.ordinal DESC`, owner, room, owner)
	if err != nil {
		return TaskBatchHistory{}, err
	}
	defer rows.Close()
	out := TaskBatchHistory{Items: []TaskBatchSummary{}}
	for rows.Next() {
		if len(out.Items) == 50 {
			out.HasOlder = true
			break
		}
		var s TaskBatchSummary
		if err := rows.Scan(&s.ID, &s.ParentRunID, &s.Ready, &s.Consumed, &s.Pending, &s.Succeeded, &s.Failed, &s.Cancelled); err != nil {
			return TaskBatchHistory{}, err
		}
		out.Items = append(out.Items, s)
	}
	return out, rows.Err()
}
