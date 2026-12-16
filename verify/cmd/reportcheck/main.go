// reportcheck 以白名單檢查 verify/reports 下的報告檔名與內容。
package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ihsieh31/alca-bots/verify/internal/report"
)

// reReportFilename 只允許 <run id>-<短 commit>.md，例如 2026-12-16T151611Z-e24f9fd.md。
var reReportFilename = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{6}Z-[0-9a-f]{7}\.md$`)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout))
}

func run(args []string, stdout io.Writer) int {
	paths, requirePass, err := parseFlags(args)
	if err != nil {
		fmt.Fprintf(stdout, "FAIL\t%s\n", err)
		return 1
	}
	failed := false
	for _, raw := range paths {
		resolved := filepath.Clean(resolvePath(raw))
		info, err := os.Lstat(resolved)
		if err != nil {
			if strings.HasSuffix(raw, ".md") {
				fmt.Fprintf(stdout, "FAIL\t%s\t找不到報告檔\n", raw)
				failed = true
			} else {
				fmt.Fprintf(stdout, "INFO\t%s\t目錄不存在，視為空\n", raw)
			}
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			fmt.Fprintf(stdout, "FAIL\t%s\t不允許符號連結\n", raw)
			failed = true
			continue
		}
		if !info.IsDir() {
			if !checkDirectFile(resolved, stdout, requirePass) {
				failed = true
			}
			continue
		}

		reportCount := 0
		pathFailed := false
		walkErr := filepath.WalkDir(resolved, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				fmt.Fprintf(stdout, "FAIL\t%s\t無法讀取：%v\n", path, walkErr)
				pathFailed = true
				return nil
			}
			if path == resolved {
				return nil
			}
			if d.IsDir() {
				fmt.Fprintf(stdout, "FAIL\t%s\t不允許子目錄\n", path)
				pathFailed = true
				return filepath.SkipDir
			}
			if d.Type()&os.ModeSymlink != 0 {
				fmt.Fprintf(stdout, "FAIL\t%s\t不允許符號連結\n", path)
				pathFailed = true
				return nil
			}
			name := d.Name()
			if name == ".gitkeep" {
				return nil
			}
			if !reReportFilename.MatchString(name) {
				fmt.Fprintf(stdout, "FAIL\t%s\t檔名必須為 <run id>-<短 commit>.md 或 .gitkeep\n", path)
				pathFailed = true
				return nil
			}
			reportCount++
			passed, allPass := checkFile(path, stdout)
			if !passed {
				pathFailed = true
			} else if requirePass && !allPass {
				fmt.Fprintf(stdout, "FAIL\t%s\t 文法通過但案例未全 PASS\n", path)
				pathFailed = true
			}
			return nil
		})
		if walkErr != nil {
			fmt.Fprintf(stdout, "FAIL\t%s\t無法掃描目錄：%v\n", raw, walkErr)
			pathFailed = true
		}
		if pathFailed {
			failed = true
		}
		if reportCount == 0 && !pathFailed {
			fmt.Fprintf(stdout, "INFO\t%s\t沒有報告\n", raw)
		}
	}
	if failed {
		return 1
	}
	return 0
}

func checkDirectFile(path string, stdout io.Writer, requirePass bool) bool {
	name := filepath.Base(path)
	if name == ".gitkeep" {
		return true
	}
	if !reReportFilename.MatchString(name) {
		fmt.Fprintf(stdout, "FAIL\t%s\t檔名必須為 <run id>-<短 commit>.md 或 .gitkeep\n", path)
		return false
	}
	passed, allPass := checkFile(path, stdout)
	if !passed {
		return false
	}
	if requirePass && !allPass {
		fmt.Fprintf(stdout, "FAIL\t%s\t 文法通過但案例未全 PASS\n", path)
		return false
	}
	return true
}

func parseFlags(args []string) ([]string, bool, error) {
	var paths []string
	requirePass := false
	for _, arg := range args {
		switch arg {
		case "-require-pass", "--require-pass":
			requirePass = true
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, false, fmt.Errorf("未知參數：%s", arg)
			}
			paths = append(paths, arg)
		}
	}
	if len(paths) == 0 {
		paths = []string{"verify/reports"}
	}
	return paths, requirePass, nil
}

func checkFile(path string, stdout io.Writer) (bool, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stdout, "FAIL\t%s\t無法讀取：%v\n", path, err)
		return false, false
	}
	content := string(data)
	problems := report.Check(content)
	if len(problems) == 0 {
		fmt.Fprintf(stdout, "PASS\t%s\n", path)
		return true, allCasesPass(content)
	}
	fmt.Fprintf(stdout, "FAIL\t%s\n", path)
	for _, problem := range problems {
		fmt.Fprintf(stdout, "  - %s\n", problem)
	}
	return false, false
}

func allCasesPass(content string) bool {
	cases := report.Cases
	if strings.HasPrefix(strings.TrimSpace(content), report.M1Title) {
		cases = report.M1Cases
	}
	seen := make(map[string]bool, len(cases))
	status := make(map[string]string, len(cases))
	var current string
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "## ") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				current = fields[1]
				for _, expected := range cases {
					if expected.ID == current {
						seen[current] = true
					}
				}
			}
			continue
		}
		if strings.HasPrefix(line, "- 狀態: ") {
			status[current] = strings.TrimPrefix(line, "- 狀態: ")
		}
	}
	for _, expected := range cases {
		if !seen[expected.ID] || status[expected.ID] != report.StatusPass {
			return false
		}
	}
	return true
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
