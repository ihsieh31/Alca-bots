// reportcheck 檢查 verify/reports 下的報告是否只含固定欄位清單內的內容。
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ihsieh31/alca-bots/verify/internal/report"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout))
}

func run(args []string, stdout io.Writer) int {
	paths := args
	if len(paths) == 0 {
		paths = []string{"verify/reports"}
	}
	failed := false
	for _, raw := range paths {
		resolved := resolvePath(raw)
		info, err := os.Stat(resolved)
		if err != nil {
			if strings.HasSuffix(raw, ".md") {
				fmt.Fprintf(stdout, "FAIL\t%s\t找不到報告檔\n", raw)
				failed = true
			} else {
				fmt.Fprintf(stdout, "INFO\t%s\t目錄不存在，視為空\n", raw)
			}
			continue
		}
		if !info.IsDir() {
			if !checkFile(resolved, stdout) {
				failed = true
			}
			continue
		}

		entries, err := os.ReadDir(resolved)
		if err != nil {
			fmt.Fprintf(stdout, "FAIL\t%s\t無法讀取目錄：%v\n", raw, err)
			failed = true
			continue
		}
		var files []string
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
				files = append(files, filepath.Join(resolved, entry.Name()))
			}
		}
		sort.Strings(files)
		if len(files) == 0 {
			fmt.Fprintf(stdout, "INFO\t%s\t沒有報告\n", raw)
			continue
		}
		for _, file := range files {
			if !checkFile(file, stdout) {
				failed = true
			}
		}
	}
	if failed {
		return 1
	}
	return 0
}

func checkFile(path string, stdout io.Writer) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stdout, "FAIL\t%s\t無法讀取：%v\n", path, err)
		return false
	}
	problems := report.Check(string(data))
	if len(problems) == 0 {
		fmt.Fprintf(stdout, "PASS\t%s\n", path)
		return true
	}
	fmt.Fprintf(stdout, "FAIL\t%s\n", path)
	for _, problem := range problems {
		fmt.Fprintf(stdout, "  - %s\n", problem)
	}
	return false
}

// resolvePath 先依目前目錄解析；找不到時再依上一層目錄解析。
// 這是為了讓 `go -C verify run ./cmd/reportcheck verify/reports`（程序 cwd 為 verify/）
// 也能指向 repo 根目錄的 verify/reports。
func resolvePath(arg string) string {
	if filepath.IsAbs(arg) {
		return arg
	}
	if _, err := os.Stat(arg); err == nil {
		return arg
	}
	if wd, err := os.Getwd(); err == nil {
		candidate := filepath.Join(filepath.Dir(wd), arg)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return arg
}
