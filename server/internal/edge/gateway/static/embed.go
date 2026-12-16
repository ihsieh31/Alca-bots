// Package static 嵌入由 embed-web.sh 複製的 Web 建置產物。
package static

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var Files embed.FS

// Root 回傳以 dist 為根目錄的唯讀檔案系統，供 http.FileServerFS 直接使用。
func Root() (fs.FS, error) {
	return fs.Sub(Files, "dist")
}

// Index 是 release 建置必須存在的入口頁；dist/.gitkeep 不算成功頁。
func Index() ([]byte, error) {
	return Files.ReadFile("dist/index.html")
}
