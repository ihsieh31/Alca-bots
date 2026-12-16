// Package audit 提供只增不改、以雜湊串鏈保護的稽核紀錄。
package audit

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// Writer 是 audit 所需的單一寫入者與讀取連線池，由 cmd 注入。
type Writer interface {
	Write(context.Context, func(*sql.Tx) error) error
	Read(context.Context) *sql.DB
}

// Publisher 在紀錄提交後轉發 audit.appended 事件，由 cmd 注入。
type Publisher interface {
	Appended(context.Context, int64, protocol.Receipt) error
}

// Log 管理稽核紀錄的寫入、查詢與驗證。
type Log struct {
	db  Writer
	pub Publisher
}

// New 建立 Audit Log；pub 為 nil 時只寫紀錄不發事件。
func New(db Writer, pub Publisher) *Log {
	return &Log{db: db, pub: pub}
}

//go:embed schema
var schemaFS embed.FS

// Schema 回傳根目錄為 schema/ 的遷移檔集合。
func Schema() fs.FS {
	return schemaFS
}
