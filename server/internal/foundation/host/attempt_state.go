package host

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// 先落盤 pending 再啟動；程序身分未寫完的停機窗口保守保留為未確認。
type attemptRecord struct {
	RunID       string `json:"run_id"`
	AttemptID   string `json:"attempt_id"`
	Generation  string `json:"generation"`
	PID         int    `json:"pid"`
	Started     string `json:"started"`
	Stopped     bool   `json:"stopped"`
	Fingerprint string `json:"fingerprint"`
}

type attemptJournal struct{ root *os.Root }

func openAttemptJournal(home string) (*attemptJournal, error) {
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := ensureRootDirs(root, ".alca/worker-state"); err != nil {
		return nil, err
	}
	dir, err := root.OpenRoot(".alca/worker-state")
	if err != nil {
		return nil, err
	}
	return &attemptJournal{root: dir}, nil
}

func recordName(key attemptKey) string {
	sum := sha256.Sum256([]byte(key.runID + "\x00" + key.attemptID))
	return hex.EncodeToString(sum[:]) + ".json"
}

func (j *attemptJournal) save(r attemptRecord) error {
	if !safePathComponent(r.RunID) || !safePathComponent(r.AttemptID) {
		return errWorkerStopUnconfirmed
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	name := recordName(attemptKey{r.RunID, r.AttemptID})
	// 不重用任何成員可預先放置的暫存檔；rename 後同步目錄。
	tmp, err := protocol.NewID("state")
	if err != nil {
		return err
	}
	file, err := j.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer j.root.Remove(tmp)
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := j.root.Rename(tmp, name); err != nil {
		return err
	}
	dir, err := j.root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (j *attemptJournal) recover() (map[attemptKey]attemptRecord, error) {
	dir, err := j.root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	records := make(map[attemptKey]attemptRecord)
	var recoveryErr error
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		info, err := j.root.Lstat(entry.Name())
		if err != nil || !info.Mode().IsRegular() {
			recoveryErr = errors.Join(recoveryErr, errWorkerStopUnconfirmed)
			continue
		}
		raw, err := j.root.ReadFile(entry.Name())
		if err != nil {
			recoveryErr = errors.Join(recoveryErr, err)
			continue
		}
		var r attemptRecord
		if json.Unmarshal(raw, &r) != nil || !safePathComponent(r.RunID) || !safePathComponent(r.AttemptID) || r.Generation == "" || recordName(attemptKey{r.RunID, r.AttemptID}) != entry.Name() {
			recoveryErr = errors.Join(recoveryErr, errWorkerStopUnconfirmed)
			continue
		}
		key := attemptKey{r.RunID, r.AttemptID}
		if !r.Stopped {
			if err := reclaimAttempt(r); err != nil {
				recoveryErr = errors.Join(recoveryErr, err)
				continue
			}
			r.Stopped = true
			if err := j.save(r); err != nil {
				recoveryErr = errors.Join(recoveryErr, err)
				continue
			}
		}
		records[key] = r
	}
	return records, recoveryErr
}

func reclaimAttempt(r attemptRecord) error {
	if r.PID <= 1 || r.Started == "" {
		return errWorkerStopUnconfirmed
	}
	started, err := processStartIdentity(r.PID)
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
		return errWorkerStopUnconfirmed
	}
	if err != nil || started != r.Started {
		// pid 已不在或已重用，仍要確認舊 pgid 沒有殘留子程序；絕不送訊號給新 pid。
		if waitProcessGroupGone(r.PID, time.Now()) {
			return nil
		}
		return errWorkerStopUnconfirmed
	}
	if r.PID == os.Getpid() {
		return errWorkerStopUnconfirmed
	}
	if err := syscall.Kill(-r.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return errWorkerStopUnconfirmed
	}
	if waitProcessGroupGone(r.PID, time.Now().Add(workerTermGrace)) {
		return nil
	}
	// 再次比對世代，避免在等待期間向重用的 pid 發訊號。
	current, err := processStartIdentity(r.PID)
	if err == nil && current == r.Started {
		_ = syscall.Kill(-r.PID, syscall.SIGKILL)
	}
	if waitProcessGroupGone(r.PID, time.Now().Add(workerKillGrace)) {
		return nil
	}
	return fmt.Errorf("host: 舊 attempt 未收回: %w", errWorkerStopUnconfirmed)
}
