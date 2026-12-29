package artifact

// format.go — artifact 落盘格式的编解码（v1 纯 JSON / v2 front-matter + 原文 body）。
//
// 为什么要有 v2：v1 把整份 Artifact（含 full_text）json.MarshalIndent 成一个 JSON，
// 正文里的换行被转义成字面 `\n`、引号变 `\"`、`<>&` 变 `\u003c`——整份正文被压成
// 一条巨型单行，磁盘上 ripgrep 跨行永远匹配不到，读侧每翻一页还得把 10MB 文本整份解进内存。
// v2 照 internal/blackboard/note.go 的先例改成两段式：
//
//	---
//	<json front-matter（元数据，不含 full_text）>
//	---
//	<raw full_text，逐字节原样>
//
// 读侧以「文件是否以 `---\n` 开头」分流：v1 存量文件仍按整份 JSON 解，不迁移、不重写
// （只有在 UpdateSummary 这类读-改-写路径上才会自然升级成 v2）。

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	// frontMatterDelim 是 v2 两段式格式的分隔符行（与 blackboard 便签同形）。
	frontMatterDelim = "---"
	// frontMatterStart/frontMatterEnd 是开头与收尾分隔符带换行的完整形态。
	frontMatterStart = frontMatterDelim + "\n"
	frontMatterEnd   = "\n" + frontMatterDelim + "\n"

	// walkBufferSize 是流式读 body 的 bufio 初始缓冲。单行长度不受它限制：
	// bufio.Reader.ReadString 遇到超长行会自己拼接片段（不像 Scanner 那样截断或报错）。
	walkBufferSize = 64 * 1024
)

// countLines 按 '\n' 切分的行数，与 len(strings.Split(text, "\n")) 同义：
// 空文本算 1 行、以 '\n' 收尾的文本多算一个末尾空行。
// 与 Split 对齐有两个好处：读侧分页的头尾数字与老实现逐字一致；0 因此可以安全地
// 当作「line_count 未记录」的哨兵（v1 老文件 / 手写文件）。
func countLines(text string) int {
	return strings.Count(text, "\n") + 1
}

// encodeArtifact 把 Artifact 序列化为 v2 两段式字节：JSON front-matter + 原文 body。
// front-matter 里不带 full_text（正文就是收尾分隔符之后的那一段），所以正文里的换行、
// 引号、`<>&` 逐字节原样落盘；body 的尾换行也不增删（round-trip 必须逐字节等价）。
func encodeArtifact(art Artifact) ([]byte, error) {
	front := art
	front.FullText = ""
	jsonBytes, err := json.MarshalIndent(front, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("artifact: marshal front-matter: %w", err)
	}
	var buf bytes.Buffer
	buf.Grow(len(frontMatterStart) + len(jsonBytes) + len(frontMatterEnd) + len(art.FullText))
	buf.WriteString(frontMatterStart)
	buf.Write(jsonBytes)
	buf.WriteString(frontMatterEnd)
	buf.WriteString(art.FullText)
	return buf.Bytes(), nil
}

// decodeArtifact 按落盘形态分流解码：
//   - 以 `---\n` 开头 → v2：切出 front-matter 解元数据，收尾分隔符之后的**原文**即 FullText；
//   - 否则 → v1：整份 JSON 反序列化（full_text 来自 JSON 字段）。
//
// 两条路都校验 schema_version 落在 [1, schemaVersion]；版本不认就明确报错，
// 绝不硬吞（读错的正文比读不到更糟）。
func decodeArtifact(id string, data []byte) (Artifact, error) {
	var (
		art  Artifact
		body string
	)
	if bytes.HasPrefix(data, []byte(frontMatterStart)) {
		fm, raw, err := splitFrontMatter(data)
		if err != nil {
			return Artifact{}, fmt.Errorf("artifact: %s: %w", id, err)
		}
		if err := json.Unmarshal(fm, &art); err != nil {
			return Artifact{}, fmt.Errorf("artifact: unmarshal front-matter %s: %w", id, err)
		}
		body = string(raw)
	} else {
		if err := json.Unmarshal(data, &art); err != nil {
			return Artifact{}, fmt.Errorf("artifact: unmarshal %s: %w", id, err)
		}
		body = art.FullText // v1：正文在 JSON 字段里
	}
	if err := checkSchemaVersion(id, art.SchemaVersion); err != nil {
		return Artifact{}, err
	}
	art.FullText = body
	fillDerived(&art, body)
	return art, nil
}

// splitFrontMatter 把 v2 字节切成 front-matter JSON 与原文 body。
// 切分点取第一个 `\n---\n`：front-matter 由 json.MarshalIndent 产出，JSON 串里的换行
// 一律是转义形式，因此其中不可能出现独占一行的 `---`。
func splitFrontMatter(data []byte) (fm, body []byte, err error) {
	rest := data[len(frontMatterStart):]
	idx := bytes.Index(rest, []byte(frontMatterEnd))
	if idx < 0 {
		return nil, nil, fmt.Errorf("malformed front-matter: missing closing delimiter")
	}
	return rest[:idx], rest[idx+len(frontMatterEnd):], nil
}

// checkSchemaVersion 只认 1（v1 纯 JSON）与 2（v2 两段式）。
func checkSchemaVersion(id string, got int) error {
	if got < 1 || got > schemaVersion {
		return fmt.Errorf("artifact: unsupported schema version %d in %s (want 1..%d)", got, id, schemaVersion)
	}
	return nil
}

// parseFrontMatter 解析 v2 front-matter：解 JSON + 校验版本，FullText 恒为空。
// 只被 LoadMeta 与 WalkBody 用 —— 这两个入口只要元数据，不碰 body。
func parseFrontMatter(id string, fmJSON []byte) (Artifact, error) {
	var art Artifact
	if err := json.Unmarshal(fmJSON, &art); err != nil {
		return Artifact{}, fmt.Errorf("artifact: unmarshal front-matter %s: %w", id, err)
	}
	if err := checkSchemaVersion(id, art.SchemaVersion); err != nil {
		return Artifact{}, err
	}
	art.FullText = ""
	return art, nil
}

// fillDerived 补齐随正文派生的计数。写侧恒有这两个值，这里兜的是 v1 老文件、
// 手写文件或从别处拷来的残缺 front-matter。
func fillDerived(art *Artifact, body string) {
	if art.CharCount == 0 && body != "" {
		art.CharCount = utf8.RuneCountInString(body)
	}
	if art.LineCount == 0 {
		art.LineCount = countLines(body)
	}
}

// readFrontMatter 在 br 上消费 v2 的 front-matter（首尾两条 `---` 行），返回 JSON 字节。
// 返回后 br 的读取位置正好是 body 的第一个字节（收尾分隔符的换行已被吃掉）。
// 调用方需先用 Peek 确认首行是 frontMatterStart。
func readFrontMatter(br *bufio.Reader) ([]byte, error) {
	if _, err := br.ReadString('\n'); err != nil { // 消费开头那条 `---`
		return nil, fmt.Errorf("read front-matter start: %w", err)
	}
	var fm bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("read front-matter: %w", err)
		}
		if strings.TrimRight(line, "\r\n") == frontMatterDelim {
			return fm.Bytes(), nil
		}
		if err == io.EOF {
			return nil, fmt.Errorf("malformed front-matter: missing closing delimiter")
		}
		fm.WriteString(line)
	}
}

// walkLines 在 br 上按行回调 fn（lineNo 从 1 开始，line 已去掉行尾的 '\n'）。
// 行序列与 strings.Split(body, "\n") 逐项一致：以 '\n' 收尾的 body 末尾会多回调一行 ""，
// 空 body 回调一行 ""。fn 返回 false 立即停止读取 —— 分页命中预算时靠它提前退出，
// 剩余正文不会被读进内存。
func walkLines(br *bufio.Reader, fn func(lineNo int, line string) bool) error {
	lineNo := 0
	endedWithNewline := false
	for {
		chunk, err := br.ReadString('\n')
		if err != nil && err != io.EOF {
			return fmt.Errorf("read body: %w", err)
		}
		if chunk == "" && err == io.EOF {
			// 到文件尾：body 为空（一行 ""），或上一段以 '\n' 收尾（Split 语义下的末尾空行）
			if lineNo == 0 || endedWithNewline {
				fn(lineNo+1, "")
			}
			return nil
		}
		lineNo++
		if !fn(lineNo, strings.TrimSuffix(chunk, "\n")) {
			return nil
		}
		if err == io.EOF {
			return nil // 末行没有换行符
		}
		endedWithNewline = true
	}
}
