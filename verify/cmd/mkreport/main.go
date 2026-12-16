// mkreport 讀取 RESULT/MEASURE log 與環境資訊，產生只含固定欄位的清理報告。
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ihsieh31/alca-bots/verify/internal/report"
)

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(value string) error {
	*m = append(*m, value)
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mkreport:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("mkreport", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var results multiFlag
	fs.Var(&results, "results", "RESULT/MEASURE log 檔（可重複指定）")
	envPath := fs.String("env", "", "環境資訊檔（key=value）")
	outPath := fs.String("out", "", "輸出報告路徑（省略則寫到 stdout）")
	stage := fs.String("stage", "M0", "報告階段：M0 或 M1（預設 M0）")
	m05 := fs.String("m0-5", report.M05Pending, "M0-5 狀態：pending、pass 或 fail")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *envPath == "" {
		return fmt.Errorf("必須指定 -env")
	}
	switch *stage {
	case "M0", "M1":
	default:
		return fmt.Errorf("無效的 -stage 值 %q（只允許 M0、M1）", *stage)
	}
	if *stage == "M0" {
		switch *m05 {
		case report.M05Pending, report.M05Pass, report.M05Fail:
		default:
			return fmt.Errorf("無效的 -m0-5 值 %q（只允許 pending、pass、fail）", *m05)
		}
	}

	meta, err := readMeta(*envPath)
	if err != nil {
		return err
	}

	var entries []report.LogEntry
	for _, path := range results {
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("讀取 results 失敗 %s: %w", path, err)
		}
		entries = append(entries, report.ParseLog(string(data))...)
	}

	if *stage == "M1" {
		content := report.RenderM1(report.BuildM1(meta, entries))
		if err := report.CheckM1(content); err != nil {
			return fmt.Errorf("產生的 M1 報告不符固定格式: %w", err)
		}
		return writeReport(*outPath, stdout, content)
	}
	content := report.Render(report.Build(meta, entries, *m05))
	return writeReport(*outPath, stdout, content)
}

func writeReport(outPath string, stdout io.Writer, content string) error {
	if outPath == "" {
		_, err := io.WriteString(stdout, content)
		return err
	}
	if dir := filepath.Dir(outPath); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(outPath, []byte(content), 0o644)
}

func readMeta(path string) (report.Meta, error) {
	f, err := os.Open(path)
	if err != nil {
		return report.Meta{}, fmt.Errorf("讀取環境資訊失敗 %s: %w", path, err)
	}
	defer f.Close()

	values := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	if err := scanner.Err(); err != nil {
		return report.Meta{}, err
	}
	return report.Meta{
		Commit:   values["commit"],
		Device:   values["device"],
		OS:       values["os"],
		Programs: values["programs"],
		TimeUTC:  values["time"],
	}, nil
}
