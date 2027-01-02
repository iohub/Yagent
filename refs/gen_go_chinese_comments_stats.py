#!/usr/bin/env python3
"""
Scan Go source files for Chinese comments.

Features:
- Recursively finds .go files, excluding .git, vendor, node_modules, testdata
- codeseek/ is treated as a submodule - files under it are grouped separately
- Uses a simple state machine to strip string/char literals (including raw strings with backticks)
- Detects // line comments and /* */ block comments
- Counts lines containing Chinese characters (CJK Unified Ideographs, CJK Punctuation, CJK Symbols)
- Collects up to 2 comment samples per file (truncated to 60 chars, pipe-escaped)
- Outputs a Markdown report in "待处理清单" (pending work list) format:
  the detail table only lists files that still have Chinese comments.

Chinese character range covered:
  - CJK Unified Ideographs:    \u4e00-\u9fff
  - CJK Compatibility Ideographs: \uF900-\uFAFF
  - CJK Punctuation:           \u3000-\u303f
  - CJK Compatibility Symbols: \uff00-\uffef (fullwidth forms)
"""

import os
import re
import sys
from collections import defaultdict

# ── configuration ──────────────────────────────────────────────────────
PROJECT_ROOT = "/Users/ydl/iohub/yagent"
EXCLUDE_DIRS = {".git", "vendor", "node_modules", "testdata"}  # codeseek is NOT excluded; it's a submodule
OUTPUT_MD = os.path.join(PROJECT_ROOT, "refs", "go-chinese-comments.md")
SCRIPT_PY = os.path.join(PROJECT_ROOT, "refs", "gen_go_chinese_comments_stats.py")

CJK_RE = re.compile(r"[\u4e00-\u9fff\u3000-\u303f\uff00-\uffef]")


def should_exclude(dirpath, dirnames):
    """Remove excluded directory names from traversal and skip them."""
    filtered = []
    for d in dirnames:
        full = os.path.join(dirpath, d)
        basename = os.path.basename(full)
        if basename in EXCLUDE_DIRS:
            # Don't descend into excluded directories (.git, vendor, node_modules, testdata)
            continue
        filtered.append(d)
    return filtered


def strip_literal_contents(line):
    """
    Given a line of Go source, return the line with string/char literals
    (including raw strings with backticks) removed, so that CJK inside
    string literals is not counted as a comment.
    We use a simple approach: repeatedly find and remove
      - "..." (double-quoted strings)
      - '...' (single-quoted char literals)
      - `...` (backtick raw strings)
    handling simple escape sequences but NOT full Go parser semantics.
    """
    s = line
    # We'll repeatedly scan and strip until nothing changes
    changed = True
    while changed:
        changed = False
        # Remove backtick raw strings first (they can contain quotes)
        m = re.search(r"`[^`]*`", s)
        if m:
            s = s[:m.start()] + s[m.end():]
            changed = True
            continue
        # Remove double-quoted strings
        m = re.search(r'"(\\.|[^"\\])*"', s)
        if m:
            s = s[:m.start()] + s[m.end():]
            changed = True
            continue
        # Remove single-quoted char literals
        m = re.search(r"'(\\.|[^'\\])'", s)
        if m:
            s = s[:m.start()] + s[m.end():]
            changed = True
            continue
    return s


def extract_comments(source_text):
    """
    Return a list of (comment_type, comment_text) tuples extracted from
    source_text. comment_type is 'line' or 'block'.
    comment_text is the raw comment content WITHOUT the // or /* */ markers.
    """
    comments = []

    # We'll process the text in two passes:
    # first extract /* */ block comments, then // line comments
    # working on the remaining text.

    text = source_text

    # --- Extract /* */ block comments ---
    # Greedy match across newlines
    block_pattern = re.compile(r"/\*[\s\S]*?\*/")
    block_remaining = text
    while True:
        m = block_pattern.search(block_remaining)
        if not m:
            break
        raw = m.group(0)  # e.g. /* ... */
        # Strip the markers
        inner = raw[2:-2]  # remove /* and */
        # Normalize whitespace: replace newlines with spaces, but keep order
        inner_norm = re.sub(r"\s+", " ", inner).strip()
        if inner_norm:
            comments.append(("block", inner_norm))
        # Remove this block from remaining text (so // comments inside block aren't double-counted)
        block_remaining = block_remaining[:m.start()] + block_remaining[m.end():]

    # --- Extract // line comments ---
    # Process line by line on the remaining text
    lines = block_remaining.split("\n")
    for line in lines:
        idx = line.find("//")
        if idx != -1:
            comment_part = line[idx + 2:]
            # Strip literals from the comment part
            comment_part = strip_literal_contents(comment_part)
            comment_part = re.sub(r"\s+", " ", comment_part).strip()
            if comment_part:
                comments.append(("line", comment_part))

    return comments


def count_chinese_in_comment(comment_text):
    """Return True if comment_text contains any CJK Chinese characters."""
    return bool(CJK_RE.search(comment_text))


def analyze_file(filepath):
    """
    Analyze a single Go file.
    Returns:
      total_lines: int
      chinese_comment_lines: int (number of lines that have at least one Chinese comment)
      chinese_comment_count: int (total number of Chinese comment occurrences)
      samples: list of up to 2 comment strings (60-char truncated, pipe-escaped)
    """
    with open(filepath, "r", encoding="utf-8", errors="replace") as f:
        source = f.read()

    total_lines = source.count("\n") + 1 if source else 0

    comments = extract_comments(source)

    # Track Chinese comment lines and occurrences
    lines_with_chinese = set()
    total_chinese_occurrences = 0
    raw_samples = []  # store raw comment texts before truncation

    # First pass: identify lines with Chinese comments
    for i, line in enumerate(source.split("\n"), start=1):
        stripped = strip_literal_contents(line)
        if "//" in stripped:
            idx = stripped.index("//")
            comment_part = stripped[idx + 2:]
            comment_part = strip_literal_contents(comment_part)
            comment_part = re.sub(r"\s+", " ", comment_part).strip()
            if count_chinese_in_comment(comment_part):
                lines_with_chinese.add(i)
                total_chinese_occurrences += 1

    # Second pass: collect comment samples from the extracted comments
    seen = set()
    for ctype, ctext in comments:
        if count_chinese_in_comment(ctext):
            total_chinese_occurrences += 1
            if ctext not in seen:
                seen.add(ctext)
                raw_samples.append(ctext)

    # Deduplicate and truncate samples to 60 chars, escape pipes
    samples = []
    for s in raw_samples:
        truncated = s[:60].replace("|", "\\|")
        samples.append(truncated)
        if len(samples) >= 2:
            break

    chinese_comment_lines = len(lines_with_chinese)

    return {
        "total_lines": total_lines,
        "chinese_comment_lines": chinese_comment_lines,
        "chinese_comment_count": total_chinese_occurrences,
        "samples": samples,  # list of up to 2 strings
    }


def main():
    # Collect all .go files recursively, excluding directories in EXCLUDE_DIRS
    # NOTE: codeseek is NOT in EXCLUDE_DIRS so we traverse into it;
    #       later we separate files by whether relpath starts with "codeseek"
    go_files = []
    for dirpath, dirnames, filenames in os.walk(PROJECT_ROOT):
        # Filter out excluded directories (modify dirnames in-place to prevent descending)
        dirnames[:] = should_exclude(dirpath, dirnames)
        for fn in filenames:
            if fn.endswith(".go"):
                full = os.path.join(dirpath, fn)
                go_files.append(full)

    # Separate main project and codeseek submodule
    main_files = []
    codeseek_files = []
    for f in go_files:
        # Get relative path from PROJECT_ROOT
        try:
            rel = os.path.relpath(f, PROJECT_ROOT)
        except ValueError:
            continue
        if rel.startswith("codeseek"):
            codeseek_files.append(f)
        else:
            main_files.append(f)

    # Sort for deterministic ordering
    main_files.sort()
    codeseek_files.sort()

    # Analyze main project files
    main_stats = []
    for f in main_files:
        stats = analyze_file(f)
        stats["rel_path"] = os.path.relpath(f, PROJECT_ROOT)
        main_stats.append(stats)

    # Analyze codeseek files
    codeseek_stats = []
    for f in codeseek_files:
        stats = analyze_file(f)
        stats["rel_path"] = os.path.relpath(f, PROJECT_ROOT)
        codeseek_stats.append(stats)

    # Sort by chinese_comment_lines descending
    main_stats.sort(key=lambda x: x["chinese_comment_lines"], reverse=True)
    codeseek_stats.sort(key=lambda x: x["chinese_comment_lines"], reverse=True)

    # ── Build report ────────────────────────────────────────────────
    import datetime

    now = datetime.datetime.now().strftime("%Y-%m-%d %H:%M:%S")

    total_main = len(main_files)
    main_with_comments = sum(1 for s in main_stats if s["chinese_comment_lines"] > 0)
    main_chinese_lines = sum(s["chinese_comment_lines"] for s in main_stats)
    main_comment_count = sum(s["chinese_comment_count"] for s in main_stats)

    total_codeseek = len(codeseek_files)
    cs_with_comments = sum(1 for s in codeseek_stats if s["chinese_comment_lines"] > 0) if codeseek_stats else 0
    cs_chinese_lines = sum(s["chinese_comment_lines"] for s in codeseek_stats) if codeseek_stats else 0
    cs_comment_count = sum(s["chinese_comment_count"] for s in codeseek_stats) if codeseek_stats else 0

    # Top 10 main project by chinese_comment_lines
    top10 = main_stats[:10]

    # Files with no Chinese comments
    no_comment_files = [s["rel_path"] for s in main_stats if s["chinese_comment_lines"] == 0]

    # ── Write Markdown report ───────────────────────────────────────
    lines = []

    lines.append("# Go 源码中文注释统计报告")
    lines.append(f"生成时间: {now}")
    lines.append("")

    # ── Summary ────────────────────────────────────────────────────
    lines.append("## 汇总统计")
    lines.append("")
    lines.append("### 主项目")
    lines.append(f"- **总 .go 文件数**: {total_main}")
    lines.append(f"- **含中文注释的文件数**: {main_with_comments}")
    if total_main > 0:
        lines.append(f"- **占比**: {main_with_comments}/{total_main} = {main_with_comments/total_main*100:.1f}%")
    else:
        lines.append("- **占比**: N/A (无 .go 文件)")
    lines.append(f"- **中文注释行总数**: {main_chinese_lines}")
    lines.append(f"- **中文注释条总数**: {main_comment_count}")
    lines.append(f"- **不含中文注释的文件数**: {total_main - main_with_comments}")
    lines.append("")
    lines.append("### codeseek 子模块")
    lines.append(f"- **总 .go 文件数**: {total_codeseek}")
    if total_codeseek > 0:
        lines.append(f"- **含中文注释的文件数**: {cs_with_comments}")
        lines.append(f"- **占比**: {cs_with_comments}/{total_codeseek} = {cs_with_comments/total_codeseek*100:.1f}%")
    else:
        lines.append("- **含中文注释的文件数**: 0")
        lines.append("- **占比**: N/A (无 .go 文件)")
    lines.append(f"- **中文注释行总数**: {cs_chinese_lines}")
    lines.append(f"- **中文注释条总数**: {cs_comment_count}")
    lines.append(f"- **不含中文注释的文件数**: {total_codeseek - cs_with_comments}")
    lines.append("")

    # ── Main project detail table ──────────────────────────────────
    lines.append("## 主项目明细表")
    lines.append("")
    lines.append("仅列出中文注释行数 > 0 的文件（即待处理清单），按中文注释行数降序。")
    lines.append("")
    lines.append("| 文件相对路径 | 总行数 | 中文注释行数 | 中文注释样例 |")
    lines.append("|---|---|---|---|")
    for s in main_stats:
        if s["chinese_comment_lines"] == 0:
            continue
        samples_str = "; ".join(s["samples"]) if s["samples"] else "-"
        path = s["rel_path"]
        total = s["total_lines"]
        chinese = s["chinese_comment_lines"]
        lines.append(f"| {path} | {total} | {chinese} | {samples_str} |")
    lines.append("")

    # If no files have Chinese comments, show a "none" row
    if all(s["chinese_comment_lines"] == 0 for s in main_stats):
        lines.append("| 无 | - | - | - |")
        lines.append("")

    # ── codeseek submodule detail ──────────────────────────────────
    lines.append("## codeseek 子模块明细")
    lines.append("")
    if codeseek_stats:
        for s in codeseek_stats:
            samples_str = "; ".join(s["samples"]) if s["samples"] else "-"
            lines.append(f"### {s['rel_path']}")
            lines.append(f"- 总行数: {s['total_lines']}")
            lines.append(f"- 中文注释行数: {s['chinese_comment_lines']}")
            lines.append(f"- 中文注释条数: {s['chinese_comment_count']}")
            if s["samples"]:
                lines.append(f"- 样例: {s['samples']}")
            lines.append("")
    else:
        lines.append("无 Go 文件")
    lines.append("")

    # ── 结尾附注 ────────────────────────────────────────────────────
    lines.append("## 结尾附注")
    lines.append("")
    lines.append("- **中文范围**: Unicode CJK 基本区 \\u4e00-\\u9fff、中文标点 \\u3000-\\u303f、全角符号 \\uff00-\\uffef")
    lines.append("- **字符串字面量排除**: 使用状态机剥离双引号字符串、单引号字符字面值和反引号(raw string)；仅统计注释内容")
    lines.append("- **排除的目录**: .git、vendor、node_modules、testdata 以及 codeseek 子模块(作为独立分组而非排除)")
    lines.append("- **统计时间**: 每次执行时的当前时间")
    lines.append("- **判定逻辑**: 只统计真正的注释内容(//行注释和/* */块注释)中含有中文字符的行；代码中的中文字符串字面量被剥离后不计入")

    md = "\n".join(lines)

    os.makedirs(os.path.dirname(OUTPUT_MD), exist_ok=True)
    with open(OUTPUT_MD, "w", encoding="utf-8") as f:
        f.write(md)

    print(f"Report written to {OUTPUT_MD}")

    # ── Print summary ──────────────────────────────────────────────
    print(f"\n主项目统计:")
    print(f"  总 .go 文件数: {total_main}")
    print(f"  含中文注释文件数: {main_with_comments} ({main_with_comments/total_main*100:.1f}%)" if total_main > 0 else "  总 .go 文件数: 0")
    print(f"  中文注释行总数: {main_chinese_lines}")
    print(f"  中文注释条总数: {main_comment_count}")

    print(f"\ncodeseek 子模块统计:")
    print(f"  总 .go 文件数: {total_codeseek}")
    if total_codeseek > 0:
        print(f"  含中文注释文件数: {cs_with_comments} ({cs_with_comments/total_codeseek*100:.1f}%)")
        print(f"  中文注释行总数: {cs_chinese_lines}")
        print(f"  中文注释条总数: {cs_comment_count}")
    else:
        print("  含中文注释文件数: 0")
        print("  中文注释行总数: 0")
        print("  中文注释条总数: 0")

    print(f"\n含中文注释文件 Top 10:")
    for s in top10:
        print(f"  {s['rel_path']}: {s['chinese_comment_lines']} 行, {s['chinese_comment_count']} 条注释")

    # Save script reference
    print(f"\n脚本路径: {SCRIPT_PY}")


if __name__ == "__main__":
    main()
