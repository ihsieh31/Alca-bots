package orchestrator

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed m2schema
var collaborationSchema embed.FS

// CollaborationMigrations is added only by the M2 composition. Existing M1
// databases continue to use Migrations without creating collaboration tables.
func CollaborationMigrations() store.MigrationSet {
	files, err := fs.Sub(collaborationSchema, "m2schema")
	if err != nil {
		panic(err)
	}
	return store.MigrationSet{Module: "orchestrator", Layer: 6, FS: files}
}

type DelegationDirectory interface {
	CheckDelegation(context.Context, string, string, string) error
}

// Collaboration owns durable task and handoff state. Its domain entry points
// are not registered by the M1 application.
type Collaboration struct {
	repo      *Repository
	directory DelegationDirectory
}

func NewCollaboration(repo *Repository, directory DelegationDirectory) *Collaboration {
	return &Collaboration{repo: repo, directory: directory}
}

type TaskSpec struct {
	AssigneeBotID string
	Instruction   string
}

type TaskState string

const (
	TaskQueued    TaskState = "queued"
	TaskRunning   TaskState = "running"
	TaskCompleted TaskState = "completed"
	TaskFailed    TaskState = "failed"
	TaskCancelled TaskState = "cancelled"
)

func (s TaskState) terminal() bool {
	return s == TaskCompleted || s == TaskFailed || s == TaskCancelled
}

type ChildTask struct {
	ID, AssigneeBotID, Instruction         string
	State                                  TaskState
	ChildRunID, ResultMessageID, ErrorCode string
}

type TaskBatch struct {
	ID, ParentRunID                       string
	Tasks                                 []ChildTask
	Succeeded, Failed, Cancelled, Pending int
	Ready, Consumed                       bool
}

type taskRows interface {
	queryRower
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readBatch(ctx context.Context, q taskRows, owner, id string) (TaskBatch, error) {
	var out TaskBatch
	var ready, consumed sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id,parent_run_id,ready_at,consumed_at FROM orchestrator_task_batches WHERE owner_user_id=? AND id=?`, owner, id).
		Scan(&out.ID, &out.ParentRunID, &ready, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskBatch{}, ErrNotFound
	}
	if err != nil {
		return TaskBatch{}, err
	}
	out.Ready, out.Consumed = ready.Valid, consumed.Valid
	rows, err := q.QueryContext(ctx, `SELECT id,assignee_bot_id,instruction,state,COALESCE(child_run_id,''),result_message_id,error_code
		FROM orchestrator_tasks WHERE owner_user_id=? AND batch_id=? ORDER BY position`, owner, id)
	if err != nil {
		return TaskBatch{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var task ChildTask
		if err := rows.Scan(&task.ID, &task.AssigneeBotID, &task.Instruction, &task.State, &task.ChildRunID, &task.ResultMessageID, &task.ErrorCode); err != nil {
			return TaskBatch{}, err
		}
		out.Tasks = append(out.Tasks, task)
		switch task.State {
		case TaskCompleted:
			out.Succeeded++
		case TaskFailed:
			out.Failed++
		case TaskCancelled:
			out.Cancelled++
		default:
			out.Pending++
		}
	}
	return out, rows.Err()
}

func (c *Collaboration) TaskBatch(ctx context.Context, owner, id string) (TaskBatch, error) {
	tx, err := c.repo.db.Read(ctx).BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return TaskBatch{}, err
	}
	defer tx.Rollback()
	out, err := readBatch(ctx, tx, owner, id)
	if err != nil {
		return TaskBatch{}, err
	}
	return out, tx.Commit()
}

func getBatchKey(ctx context.Context, q queryRower, owner, parent, key string) (string, string, error) {
	var id, hash string
	err := q.QueryRowContext(ctx, `SELECT id,request_hash FROM orchestrator_task_batches WHERE owner_user_id=? AND parent_run_id=? AND dispatch_key=?`, owner, parent, key).
		Scan(&id, &hash)
	return id, hash, err
}

// CreateTaskBatch seals a finite set of ordered child work in one transaction.
// A stable dispatch key owned by the parent run prevents duplicate children.
func (c *Collaboration) CreateTaskBatch(ctx context.Context, owner, parent, key string, tasks []TaskSpec) (TaskBatch, error) {
	return c.createTaskBatch(ctx, owner, parent, key, tasks, false)
}

// CreateOwnerTaskBatch also accepts a completed source run for manual follow-up.
func (c *Collaboration) CreateOwnerTaskBatch(ctx context.Context, owner, parent, key string, tasks []TaskSpec) (TaskBatch, error) {
	if len(tasks) > 4 {
		return TaskBatch{}, ErrInvalidRequest
	}
	for _, task := range tasks {
		if len(task.Instruction) > 4096 {
			return TaskBatch{}, ErrInvalidRequest
		}
	}
	return c.createTaskBatch(ctx, owner, parent, key, tasks, true)
}

func (c *Collaboration) createTaskBatch(ctx context.Context, owner, parent, key string, tasks []TaskSpec, manual bool) (TaskBatch, error) {
	if owner == "" || parent == "" || strings.TrimSpace(key) == "" || len(key) > 256 || len(tasks) == 0 {
		return TaskBatch{}, ErrInvalidRequest
	}
	specs := append([]TaskSpec(nil), tasks...)
	for i, task := range specs {
		task.Instruction = strings.TrimSpace(task.Instruction)
		if task.AssigneeBotID == "" || task.Instruction == "" {
			return TaskBatch{}, ErrInvalidRequest
		}
		specs[i] = task
	}
	hash, err := collaborationHash(specs)
	if err != nil {
		return TaskBatch{}, err
	}
	db := c.repo.db.Read(ctx)
	if id, old, e := getBatchKey(ctx, db, owner, parent, key); e == nil {
		if hash != old {
			return TaskBatch{}, ErrConflict
		}
		return c.TaskBatch(ctx, owner, id)
	} else if !errors.Is(e, sql.ErrNoRows) {
		return TaskBatch{}, e
	}
	run, err := c.repo.Get(ctx, owner, parent)
	if err != nil {
		return TaskBatch{}, err
	}
	if c.directory == nil {
		return TaskBatch{}, ErrNotAvailable
	}
	for _, spec := range specs {
		if err := c.directory.CheckDelegation(ctx, owner, run.BotID, spec.AssigneeBotID); err != nil {
			return TaskBatch{}, err
		}
	}
	var out TaskBatch
	err = c.repo.db.Write(ctx, func(tx *sql.Tx) error {
		id, old, err := getBatchKey(ctx, tx, owner, parent, key)
		if err == nil {
			if hash != old {
				return ErrConflict
			}
			out, err = readBatch(ctx, tx, owner, id)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var state protocol.RunState
		var cancellationRequested bool
		err = tx.QueryRowContext(ctx, `SELECT state,cancel_requested FROM orchestrator_runs WHERE owner_user_id=? AND id=?`, owner, parent).Scan(&state, &cancellationRequested)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cancellationRequested || (state != protocol.RunRunning && !(manual && state == protocol.RunCompleted)) {
			return ErrConflict
		}
		if manual {
			var pending int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orchestrator_tasks WHERE owner_user_id=? AND state IN ('queued','running')`, owner).Scan(&pending); err != nil {
				return err
			}
			if pending+len(specs) > 24 {
				return ErrConflict
			}
		}
		id, err = protocol.NewID("batch")
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO orchestrator_task_batches(id,owner_user_id,parent_run_id,dispatch_key,request_hash)
			VALUES(?,?,?,?,?)`, id, owner, parent, key, hash); err != nil {
			return err
		}
		for i, spec := range specs {
			taskID, err := protocol.NewID("task")
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO orchestrator_tasks(id,owner_user_id,batch_id,position,assignee_bot_id,instruction,state)
				VALUES(?,?,?,?,?,?,'queued')`, taskID, owner, id, i, spec.AssigneeBotID, spec.Instruction); err != nil {
				return err
			}
		}
		out, err = readBatch(ctx, tx, owner, id)
		return err
	})
	return out, err
}

// BindTaskRun only accepts a child created for the registered task by using
// taskID as its stable trigger reference. The same binding can be replayed.
func (c *Collaboration) BindTaskRun(ctx context.Context, owner, taskID, childRunID string) error {
	if owner == "" || taskID == "" || childRunID == "" {
		return ErrInvalidRequest
	}
	return c.repo.db.Write(ctx, func(tx *sql.Tx) error {
		var state TaskState
		var old, assignee, parent string
		err := tx.QueryRowContext(ctx, `SELECT t.state,COALESCE(t.child_run_id,''),t.assignee_bot_id,b.parent_run_id
			FROM orchestrator_tasks t JOIN orchestrator_task_batches b ON b.id=t.batch_id AND b.owner_user_id=t.owner_user_id
			WHERE t.owner_user_id=? AND t.id=?`, owner, taskID).Scan(&state, &old, &assignee, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if old == childRunID {
			return nil
		}
		if state != TaskQueued || old != "" || parent == childRunID {
			return ErrConflict
		}
		var gotBot, trigger string
		err = tx.QueryRowContext(ctx, `SELECT bot_id,trigger_ref FROM orchestrator_runs WHERE owner_user_id=? AND id=?`, owner, childRunID).Scan(&gotBot, &trigger)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if gotBot != assignee || trigger != taskID {
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE orchestrator_tasks SET child_run_id=?, state='running' WHERE owner_user_id=? AND id=?`, childRunID, owner, taskID)
		return err
	})
}

type TaskOutcome struct {
	ChildRunID                 string
	State                      TaskState
	ResultMessageID, ErrorCode string
}

// FinishTask's input is for trusted lifecycle integration. A successful
// child outcome is checked against its already-committed final message.
func (c *Collaboration) FinishTask(ctx context.Context, owner, taskID string, outcome TaskOutcome) (TaskBatch, error) {
	if owner == "" || taskID == "" || !outcome.State.terminal() ||
		(outcome.State == TaskCompleted && (outcome.ResultMessageID == "" || outcome.ErrorCode != "")) ||
		(outcome.State != TaskCompleted && outcome.ResultMessageID != "") {
		return TaskBatch{}, ErrInvalidRequest
	}
	var out TaskBatch
	err := c.repo.db.Write(ctx, func(tx *sql.Tx) error {
		var batch, child, result, code string
		var state TaskState
		err := tx.QueryRowContext(ctx, `SELECT batch_id,COALESCE(child_run_id,''),state,result_message_id,error_code FROM orchestrator_tasks
			WHERE owner_user_id=? AND id=?`, owner, taskID).Scan(&batch, &child, &state, &result, &code)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if child != outcome.ChildRunID {
			return ErrConflict
		}
		if state.terminal() {
			if state != outcome.State || result != outcome.ResultMessageID || code != outcome.ErrorCode {
				return ErrConflict
			}
			out, err = readBatch(ctx, tx, owner, batch)
			return err
		}
		if child == "" {
			if outcome.State == TaskCompleted {
				return ErrConflict
			}
		} else {
			var runState protocol.RunState
			var final string
			err = tx.QueryRowContext(ctx, `SELECT state,COALESCE(final_message_id,'') FROM orchestrator_runs WHERE owner_user_id=? AND id=?`, owner, child).
				Scan(&runState, &final)
			if err != nil {
				return err
			}
			if string(runState) != string(outcome.State) || (outcome.State == TaskCompleted && final != outcome.ResultMessageID) {
				return ErrConflict
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE orchestrator_tasks SET state=?,result_message_id=?,error_code=? WHERE owner_user_id=? AND id=?`,
			outcome.State, outcome.ResultMessageID, outcome.ErrorCode, owner, taskID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE orchestrator_task_batches SET ready_at=? WHERE owner_user_id=? AND id=? AND ready_at IS NULL
			AND NOT EXISTS(SELECT 1 FROM orchestrator_tasks WHERE owner_user_id=? AND batch_id=? AND state IN('queued','running'))`,
			nowText(), owner, batch, owner, batch); err != nil {
			return err
		}
		out, err = readBatch(ctx, tx, owner, batch)
		return err
	})
	return out, err
}

// PendingSummaries returns stable IDs for an at-least-once recovery consumer.
func (c *Collaboration) PendingSummaries(ctx context.Context, owner string, limit int) ([]string, error) {
	if owner == "" || limit <= 0 {
		return nil, ErrInvalidRequest
	}
	rows, err := c.repo.db.Read(ctx).QueryContext(ctx, `SELECT id FROM orchestrator_task_batches WHERE owner_user_id=? AND ready_at IS NOT NULL AND consumed_at IS NULL
		ORDER BY ready_at,id LIMIT ?`, owner, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// AcknowledgeSummary runs after the consumer durably commits its effect using
// the batch ID as its idempotency key; process-local delivery is not proof.
func (c *Collaboration) AcknowledgeSummary(ctx context.Context, owner, id string) error {
	return c.repo.db.Write(ctx, func(tx *sql.Tx) error {
		var ready sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT ready_at FROM orchestrator_task_batches WHERE owner_user_id=? AND id=?`, owner, id).Scan(&ready)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !ready.Valid {
			return ErrConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE orchestrator_task_batches SET consumed_at=COALESCE(consumed_at,?) WHERE owner_user_id=? AND id=?`, nowText(), owner, id)
		return err
	})
}

func collaborationHash(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

type OpenTask struct{ ID, Parent, Assignee, Instruction, Child string }

func (c *Collaboration) OpenTasks(ctx context.Context, owner string) ([]OpenTask, error) {
	rows, err := c.repo.db.Read(ctx).QueryContext(ctx, `SELECT t.id,b.parent_run_id,t.assignee_bot_id,t.instruction,COALESCE(t.child_run_id,'') FROM orchestrator_tasks t JOIN orchestrator_task_batches b ON b.id=t.batch_id AND b.owner_user_id=t.owner_user_id WHERE t.owner_user_id=? AND t.state IN('queued','running') ORDER BY b.id,t.position`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenTask
	for rows.Next() {
		var task OpenTask
		if err := rows.Scan(&task.ID, &task.Parent, &task.Assignee, &task.Instruction, &task.Child); err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	return out, rows.Err()
}

func (c *Collaboration) QueueTask(ctx context.Context, owner, id string, m protocol.Message) error {
	return c.repo.db.Write(ctx, func(tx *sql.Tx) error {
		var assignee, child, parent string
		var state TaskState
		err := tx.QueryRowContext(ctx, `SELECT t.assignee_bot_id,COALESCE(t.child_run_id,''),b.parent_run_id,t.state FROM orchestrator_tasks t JOIN orchestrator_task_batches b ON b.id=t.batch_id AND b.owner_user_id=t.owner_user_id WHERE t.owner_user_id=? AND t.id=?`, owner, id).Scan(&assignee, &child, &parent, &state)
		if err != nil {
			return err
		}
		if child != "" || state != TaskQueued {
			return nil
		}
		var runState string
		var cancelled bool
		if err := tx.QueryRowContext(ctx, `SELECT state,cancel_requested FROM orchestrator_runs WHERE owner_user_id=? AND id=?`, owner, parent).Scan(&runState, &cancelled); err != nil {
			return err
		}
		if cancelled || runState == "cancelled" || runState == "failed" {
			return ErrConflict
		}
		if m.OwnerUserID != owner || m.ID == "" || m.RoomID == "" || m.Seq != 1 {
			return ErrInvalidRequest
		}
		run, err := protocol.NewID("run")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO orchestrator_runs(id,owner_user_id,bot_id,room_id,task_id,trigger_kind,trigger_ref,trigger_seq,mode,state,queued_at) VALUES(?,?,?,?,?,'task',?,?,'normal','queued',?)`, run, owner, assignee, m.RoomID, id, m.ID, m.Seq, nowText()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE orchestrator_tasks SET state='running',child_run_id=? WHERE owner_user_id=? AND id=?`, run, owner, id)
		return err
	})
}

// CancelInterruptedTaskChild seals a previously reaped child when its parent
// can no longer finish. The same run row is used by Resume, so a replay cannot
// requeue an interrupted child after this cancellation commits.
func (c *Collaboration) CancelInterruptedTaskChild(ctx context.Context, owner, taskID, childID string) (protocol.Run, error) {
	err := c.repo.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE orchestrator_runs
			SET state='cancelled',winner=?,cancel_requested=1,error_code='',ended_at=?
			WHERE owner_user_id=? AND id=? AND state='interrupted' AND winner IS NULL
			AND EXISTS (
				SELECT 1 FROM orchestrator_tasks t
				JOIN orchestrator_task_batches b ON b.id=t.batch_id AND b.owner_user_id=t.owner_user_id
				JOIN orchestrator_runs parent ON parent.id=b.parent_run_id AND parent.owner_user_id=b.owner_user_id
				WHERE t.owner_user_id=? AND t.id=? AND t.child_run_id=?
				  AND t.state='running' AND parent.state IN ('cancelled','failed')
			)`, winnerCancel, nowText(), owner, childID, owner, taskID, childID)
		return err
	})
	if err != nil {
		return protocol.Run{}, err
	}
	return c.repo.Get(ctx, owner, childID)
}
