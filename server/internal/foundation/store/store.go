// Package store 提供 SQLite 連線、單一寫入協程、交易與遷移。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

const (
	defaultReadConnections = 4
	defaultQueueSize       = 64
	busyTimeoutMS          = 5000
)

// Options 設定讀取連線池大小與寫入佇列長度；零值使用預設值。
type Options struct {
	ReadConnections int
	QueueSize       int
}

// DB 是一個 SQLite 資料庫，包含並行讀取連線池與單一寫入協程。
type DB struct {
	path      string
	read      *sql.DB
	writeDB   *sql.DB
	writer    *writer
	closeOnce sync.Once
	closeErr  error
}

// Open 開啟資料庫、檢查完整性、啟用 WAL 並建立讀寫連線。
func Open(path string, opts Options) (*DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store: 資料庫路徑不可為空")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: 解析資料庫路徑: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o700); err != nil {
		return nil, fmt.Errorf("store: 建立資料庫目錄: %w", err)
	}

	readConns := opts.ReadConnections
	if readConns <= 0 {
		readConns = defaultReadConnections
	}

	writeDSN := sqliteDSN(absPath, []string{
		"foreign_keys(1)",
		fmt.Sprintf("busy_timeout(%d)", busyTimeoutMS),
		"synchronous(FULL)",
	}, "immediate")
	writeDB, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("store: 開啟寫入連線: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	ctx := context.Background()
	if err := writeDB.PingContext(ctx); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("store: 連線資料庫: %w", err)
	}
	if err := checkQuickCheck(ctx, writeDB); err != nil {
		_ = writeDB.Close()
		return nil, err
	}
	if err := configureWriter(ctx, writeDB); err != nil {
		_ = writeDB.Close()
		return nil, err
	}
	if err := secureDBFiles(absPath); err != nil {
		_ = writeDB.Close()
		return nil, err
	}

	readDSN := sqliteDSN(absPath, []string{
		"foreign_keys(1)",
		fmt.Sprintf("busy_timeout(%d)", busyTimeoutMS),
	}, "")
	readDB, err := sql.Open("sqlite", readDSN)
	if err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("store: 開啟讀取連線池: %w", err)
	}
	readDB.SetMaxOpenConns(readConns)
	readDB.SetMaxIdleConns(readConns)
	readDB.SetConnMaxLifetime(0)
	if err := readDB.PingContext(ctx); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		return nil, fmt.Errorf("store: 連線讀取連線池: %w", err)
	}

	d := &DB{
		path:    absPath,
		read:    readDB,
		writeDB: writeDB,
	}
	d.writer = newWriter(writeDB, opts.QueueSize)
	return d, nil
}

// Read 回傳並行讀取用的連線池。
func (d *DB) Read(_ context.Context) *sql.DB {
	return d.read
}

// Write 將交易排入單一寫入協程，並等待交易提交結果。ctx 在排隊與執行期間
// 都會生效；callback 內不得再呼叫 Write、RPC 或發佈事件。
func (d *DB) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	return d.writer.write(ctx, fn)
}

// Close 停止接受新寫入、排空已接受的寫入，然後關閉所有連線。
func (d *DB) Close() error {
	d.closeOnce.Do(func() {
		d.writer.close()
		var errs []error
		if err := d.read.Close(); err != nil {
			errs = append(errs, fmt.Errorf("store: 關閉讀取連線池: %w", err))
		}
		if err := d.writeDB.Close(); err != nil {
			errs = append(errs, fmt.Errorf("store: 關閉寫入連線: %w", err))
		}
		d.closeErr = errors.Join(errs...)
	})
	return d.closeErr
}

func sqliteDSN(path string, pragmas []string, txlock string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	q := u.Query()
	for _, pragma := range pragmas {
		q.Add("_pragma", pragma)
	}
	if txlock != "" {
		q.Set("_txlock", txlock)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func checkQuickCheck(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA quick_check")
	if err != nil {
		return fmt.Errorf("store: quick_check 失敗: %w", err)
	}
	defer rows.Close()

	var results []string
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return fmt.Errorf("store: 讀取 quick_check 結果: %w", err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: quick_check 失敗: %w", err)
	}
	if len(results) != 1 || !strings.EqualFold(strings.TrimSpace(results[0]), "ok") {
		return fmt.Errorf("store: quick_check 失敗: %s", strings.Join(results, "; "))
	}
	return nil
}

func configureWriter(ctx context.Context, db *sql.DB) error {
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&mode); err != nil {
		return fmt.Errorf("store: 設定 WAL 模式: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(mode), "wal") {
		return fmt.Errorf("store: 無法啟用 WAL 模式，目前為 %q", mode)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA synchronous = FULL"); err != nil {
		return fmt.Errorf("store: 設定 synchronous: %w", err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		return fmt.Errorf("store: 設定 foreign_keys: %w", err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", busyTimeoutMS)); err != nil {
		return fmt.Errorf("store: 設定 busy_timeout: %w", err)
	}
	var foreignKeys int
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		return fmt.Errorf("store: 讀取 foreign_keys: %w", err)
	}
	if foreignKeys != 1 {
		return errors.New("store: foreign_keys 未啟用")
	}
	var busyTimeout int
	if err := db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		return fmt.Errorf("store: 讀取 busy_timeout: %w", err)
	}
	if busyTimeout != busyTimeoutMS {
		return fmt.Errorf("store: busy_timeout 為 %d，期望 %d", busyTimeout, busyTimeoutMS)
	}
	return nil
}

func secureDBFiles(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, 0o600); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("store: 設定資料庫檔案權限: %w", err)
		}
	}
	return nil
}
