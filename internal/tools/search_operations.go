package tools

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"yagent/internal/embedbin"
	"yagent/internal/util"
)

// maxGrepMatches 是 grep_search 单次返回的匹配条数上限。**内部常量，不是工具参数** ——
// 加参数会改工具 schema 与 tool_surfaces.golden。超限的行照样读、照样数，只是不入列：
// 10MB 输出整段读进内存再切会把"匹配太多"变成"内存里躺着十条 MB 字符串"，而 total /
// omitted 如实才让模型知道还有多少没看到。
const maxGrepMatches = 200

// rgPath returns the path to the rg binary, preferring the embedded one
func rgPath() string {
	if path, err := embedbin.BinPath("rg"); err == nil {
		if _, statErr := os.Stat(path); statErr == nil {
			return path
		}
	}
	return "rg" // fallback to system rg
}

// SearchOperationsTool 实现搜索相关工具
type SearchOperationsTool struct {
	workingDir string
}

func NewSearchOperationsTool(workingDir string) *SearchOperationsTool {
	return &SearchOperationsTool{
		workingDir: workingDir,
	}
}

// ExecuteGrepSearch 实现grep_search工具
func (t *SearchOperationsTool) ExecuteGrepSearch(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	query, ok := params["query"].(string)
	if !ok {
		return nil, util.WrapError(ctx, fmt.Errorf("query parameter must be a string"), "executeGrepSearch")
	}

	searchDir, _ := params["search_directory"].(string)
	if searchDir == "" {
		searchDir = t.workingDir
	} else {
		if !filepath.IsAbs(searchDir) {
			searchDir = filepath.Join(t.workingDir, searchDir)
		}
	}

	// 默认排除的非源码目录
	defaultExcludeDirs := []string{
		".git", "node_modules", "target", "build", "dist", "vendor",
		"__pycache__", ".venv", "venv", "env", ".env", "logs",
		"out", "bin", "obj", "pkg", "tmp", "temp", ".tmp",
		".sass-cache", ".next", ".nuxt", ".cache", ".idea",
		".vscode", ".history", "coverage", ".nyc_output",
		".gradle", ".mvn", "mvnw", ".settings", ".project",
		".classpath", "nbproject", ".externalNativeBuild",
		".cxx", ".react", ".expo", ".yarn", "pnpm-lock.json",
		".pnpm-store", ".yarn-cache", ".yarn-integrity",
		".DS_Store", "Thumbs.db", ".directory",
	}

	// 构建rg命令
	// rg -n --no-heading --with-filename --line-number --color=never --smart-case -e "query" "directory"
	args := []string{
		"--line-number",
		"--with-filename",
		"--no-heading",
		"--color=never",
		"--smart-case",
	}

	// 添加默认排除目录
	for _, dir := range defaultExcludeDirs {
		args = append(args, "-g", "!"+dir)
	}

	args = append(args, "-e", query, searchDir)

	cmd := exec.CommandContext(ctx, rgPath(), args...)
	// 流式读 stdout 而不是 CombinedOutput：大匹配集下 10MB 输出整段驻留内存再 split 是
	// 纯粹的浪费，而这里逐行读到 EOF、只保留前 maxGrepMatches 条，内存与上限同阶。
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, util.WrapError(ctx, err, "executeGrepSearch::StdoutPipe")
	}
	// stderr 单独收（错误文本要进 error，不该混进 matches）；rg 的错误输出很小，但仍旧
	// 走上限缓冲，避免一条路径异常把内存吃满。
	var stderr limitedBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, util.WrapError(ctx, err, "executeGrepSearch::Start")
	}

	matches := []string{}
	total := 0
	reader := bufio.NewReader(stdout)
	for {
		line, readErr := reader.ReadString('\n')
		if trimmed := strings.TrimRight(line, "\r\n"); trimmed != "" {
			total++
			if len(matches) < maxGrepMatches {
				matches = append(matches, trimmed)
			}
		}
		if readErr != nil {
			break
		}
	}
	waitErr := cmd.Wait()

	if waitErr != nil {
		// rg 用退出码 1 表示"没有找到匹配"，不是失败；2 才是真错误。
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 1 {
			return grepSearchResult(matches[:0], 0), nil
		}
		return nil, util.WrapError(ctx, fmt.Errorf("%w: %s", waitErr, stderr.String()), "executeGrepSearch::Wait")
	}
	return grepSearchResult(matches, total), nil
}

// grepSearchResult 组装返回体。count 只数真正列出的条数（与 len(matches) 自洽），
// total / omitted 说明还有多少没被列出 —— 模型据此收窄查询而不是以为"就这些"。
func grepSearchResult(matches []string, total int) map[string]interface{} {
	omitted := total - len(matches)
	res := map[string]interface{}{
		"matches":   matches,
		"count":     len(matches),
		"total":     total,
		"omitted":   omitted,
		"truncated": omitted > 0,
	}
	if omitted > 0 {
		res["note"] = fmt.Sprintf("只列出前 %d 条匹配（共 %d 条，省略 %d 条）：请收窄 query 或 search_directory 后重试", len(matches), total, omitted)
	}
	return res
}

// limitedBuffer 只保留前 maxGrepStderrBytes 字节：rg 的 stderr 是错误文本，不需要全量。
type limitedBuffer struct {
	buf bytes.Buffer
}

const maxGrepStderrBytes = 4096

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxGrepStderrBytes - b.buf.Len(); room > 0 {
		if len(p) > room {
			b.buf.Write(p[:room])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return strings.TrimSpace(b.buf.String())
}

var _ io.Writer = (*limitedBuffer)(nil)
