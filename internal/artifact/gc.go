package artifact

// gc.go — artifact 磁盘清理（TTL + 每项目配额）。
//
// 为什么需要它：artifact 是"只写不删"的（前三个 Phase 只加了读侧能力：LoadMeta /
// WalkBody / List / search_artifact），`{root}/{projectID}/` 下的文件会无限堆积。
// docs/plasma-architecture.md 明确写着「artifact 无 GC 的坑不重犯」，本文件就是那个坑的补丁。
//
// 可复用先例：internal/blackboard/gc.go 的 GC(opts, activeBoardIDs) —— 幂等、无状态、
// 显式 Lstat 拒 symlink、单条失败 slog.Warn 后 continue、零值=不做、只有根目录
// ReadDir 的非 NotExist 错误才返回 error。取向逐条照搬，只有一处刻意不同，见下。
//
// **TTL 的判据是单个 artifact 的创建时间，不是项目目录的 mtime**：
// blackboard 的 board 是会话级容器（一次会话一个板，整板过期合理），所以它看目录 mtime；
// artifact 的 project 是长期容器（一个仓库一个目录，每次新写入都会刷新 project 目录的
// mtime），照搬目录 mtime 判 TTL 会永远不触发 —— 只要还在这个项目干活，老 artifact 就
// 永远不会被清掉。所以这里逐文件判它的自身创建时间。
//
// **已知缺口（本轮不做，产品决策未定）**：本清理不看引用关系 —— 一份 artifact 可能正被
// 某条 blackboard 便签的 artifact_ids、某轮 messages 的引用文本或某个 agent 的
// AgentResult.ArtifactRef 指着，GC 照样会把它删掉（被删之后 read_artifact 会回
// "artifact not found"）。要豁免必须先有一份"谁引用了它"的索引，而 artifact 包目前
// 没有任何反向引用信息（引用在 blackboard / memory 各包手里），跨包建索引不是清理逻辑
// 能单方面决定的事。默认关闭（两个阈值都为 0 = 一件都不删）就是为了让这个缺口在
// 用户显式打开开关之前不产生任何影响。

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// GCOptions 是 artifact 清理参数。**零值与负值都表示"不做这件事"** ——
// 也就是说默认的一对零值不会删掉任何文件，删除必须由用户显式打开。
type GCOptions struct {
	// TTL 是单个 artifact 的存活时长：创建时间比 now-TTL 更早的删除。
	// <=0 表示不做 TTL 淘汰。
	TTL time.Duration
	// MaxFilesPerProject 是单个 projectID 目录保留的最新 artifact 个数，
	// 超出时按文件名升序（= 时间序）删最旧的，直到 <= 上限。
	// <=0 表示不做配额淘汰。
	MaxFilesPerProject int
}

// artifactIDTimeLayout 是 ID 前缀 {YYYYMMDD-HHmmss} 的布局（UTC）。
// 单独定义是为了让长度（len(artifactIDTimeLayout) == 15）能直接当切片边界用。
const artifactIDTimeLayout = "20060102-150405"

// GC 清理 artifact 根目录，返回删除的文件数。
//
// 根目录与写侧同源：走 DefaultStore()（即每次读 YAGENT_ARTIFACT_ROOT，未设置时为
// ~/.yagent/data/artifacts），绝不另立一套路径解析。
//
// 幂等、无状态、可重入；只有根目录 ReadDir 的非 NotExist 错误才返回 error ——
// 单个文件删不掉只 slog.Warn 后继续，不能让一个坏条目挡住整轮清理。
// 调用方（internal/app 的启动装配）负责决定要不要调：YAGENT_ARTIFACT_DISABLE=1 时跳过，
// 与写侧共用同一个 kill switch。
func GC(opts GCOptions) (removed int, err error) {
	// 两个阈值都没开：一件都不删，连目录都不用读（"默认不启用删除"的落点）。
	if opts.TTL <= 0 && opts.MaxFilesPerProject <= 0 {
		return 0, nil
	}
	start := time.Now()
	removed, err = gcRoot(DefaultStore(), opts)
	if err != nil {
		return removed, err
	}
	// 埋点：removed 计数 + 耗时 + opts（写侧零埋点的现状在这里补上，否则清理是否生效
	// 无从度量）。清理跑在启动路径上、每次进程一条，所以安静时不刷屏：删到东西才 Info，
	// 空跑走 Debug。日志里没有任何正文。
	attrs := []any{
		"removed", removed,
		"ttl", opts.TTL.String(),
		"max_files_per_project", opts.MaxFilesPerProject,
		"duration_ms", time.Since(start).Milliseconds(),
	}
	if removed > 0 {
		slog.Info("artifact: gc", attrs...)
	} else {
		slog.Debug("artifact: gc", attrs...)
	}
	return removed, nil
}

// gcRoot 遍历根目录的一层子目录（每个 = 一个 projectID）。
func gcRoot(s *Store, opts GCOptions) (int, error) {
	root := s.root
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil // 还没落过任何 artifact：不是错误
		}
		return 0, fmt.Errorf("artifact: gc read root: %w", err)
	}

	now := time.Now()
	removed := 0
	for _, e := range entries {
		name := e.Name()
		// projectID 白名单与读写路径同源：不合法的目录（人手放进去的杂物、日后的新布局）
		// 一律不碰 —— 清理是破坏性操作，判据只能比读路径更严，不能更松。
		if !projectIDPattern.MatchString(name) {
			slog.Debug("artifact: gc skips a root entry that is not a project dir", "root", root, "entry", name)
			continue
		}
		dir := filepath.Join(root, name)
		// 显式 Lstat 而不是只看 DirEntry 的类型位：本包绝不跟随 symlink，
		// 跟随意味着按别处的目录内容删别处的文件。
		fi, err := os.Lstat(dir)
		if err != nil {
			slog.Warn("artifact: gc cannot stat project dir, skipping", "project_id", name, "error", err)
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			slog.Warn("artifact: gc refuses to descend into a symlinked project dir", "root", root, "entry", name)
			continue
		}
		if !fi.IsDir() {
			slog.Debug("artifact: gc skips a non-directory root entry", "root", root, "entry", name)
			continue
		}
		removed += gcProject(s, name, dir, opts, now)
	}
	return removed, nil
}

// gcCandidate 是一个待判定/待删除的 artifact 文件。
type gcCandidate struct {
	id      string
	path    string
	modTime time.Time // 文件 mtime：ID 与 front-matter 都取不到创建时间时的兜底
}

// gcProject 清理单个项目目录：先 TTL，再配额（两者可同时生效）。
func gcProject(s *Store, projectID, dir string, opts GCOptions, now time.Time) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Warn("artifact: gc cannot scan project dir, skipping", "project_id", projectID, "error", err)
		return 0
	}

	cands := make([]gcCandidate, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !idPattern.MatchString(id) {
			continue // 非法文件名（.tmp 残留、杂物）、目录
		}
		path := filepath.Join(dir, name)
		// IsRegular() 对 symlink 是 false（DirEntry 不跟随 symlink），这里再叠一次
		// Lstat：有些文件系统 d_type 是 DT_UNKNOWN，Type() 那时不可信，而这条路是删除。
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		cands = append(cands, gcCandidate{id: id, path: path, modTime: fi.ModTime()})
	}
	if len(cands) == 0 {
		return 0
	}

	removed := 0
	// ① TTL：逐个文件判它自己的创建时间。
	// 删不掉的（权限、被占用）留在盘上，因此还要参与下面的配额计数 —— 否则
	// "配额说只留 3 个、盘上却有 4 个"这种自相矛盾的状态会被日志掩盖。
	survivors := make([]gcCandidate, 0, len(cands))
	for _, c := range cands {
		if opts.TTL > 0 {
			if now.Sub(artifactCreatedAt(s, projectID, c)) > opts.TTL {
				if removeCandidate(c, projectID, "ttl") {
					removed++
				} else {
					survivors = append(survivors, c)
				}
				continue
			}
		}
		survivors = append(survivors, c)
	}

	// ② 配额：ID 以 UTC 时间戳开头 ⇒ 按 ID 升序排完，前面就是最旧的。
	if opts.MaxFilesPerProject > 0 && len(survivors) > opts.MaxFilesPerProject {
		sort.Slice(survivors, func(i, j int) bool { return survivors[i].id < survivors[j].id })
		for _, c := range survivors[:len(survivors)-opts.MaxFilesPerProject] {
			if removeCandidate(c, projectID, "quota") {
				removed++
			}
		}
	}
	return removed
}

// artifactCreatedAt 判定单个 artifact 的创建时间（TTL 的唯一判据）。
//
// 三级回退，前两级都不打开正文：
//  1. ID 前缀里的 UTC 时间戳 —— 写侧 newArtifactID() 恒用它，绝大多数情况下到这一级就结束，
//     连文件都不用打开（GC 扫一个几千文件的目录不该变成几千次 open+parse）；
//  2. front-matter 的 created_at（LoadMeta 只读元数据）—— 兜 ID 时间戳解析失败的形态
//     （比如手工造的文件用了非日期 ID）；
//  3. 文件 mtime —— 坏文件、残缺 front-matter 的兜底：一定要给它一个时间，否则这类文件
//     永远不会过期，会永远赖在盘上。
func artifactCreatedAt(s *Store, projectID string, c gcCandidate) time.Time {
	if t, ok := timeFromArtifactID(c.id); ok {
		return t
	}
	if meta, err := s.LoadMeta(projectID, c.id); err == nil {
		if t, err := time.Parse(time.RFC3339, meta.CreatedAt); err == nil {
			return t
		}
	}
	return c.modTime
}

// timeFromArtifactID 从 {YYYYMMDD-HHmmss UTC}-{8 hex} 形态的 ID 解析出创建时间。
// 解析失败（非法日期、长度不足）返回 ok=false，由调用方回退到 front-matter / mtime。
func timeFromArtifactID(id string) (time.Time, bool) {
	if len(id) < len(artifactIDTimeLayout) {
		return time.Time{}, false
	}
	t, err := time.Parse(artifactIDTimeLayout, id[:len(artifactIDTimeLayout)])
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// removeCandidate 删一个 artifact 文件，返回是否计作"已删除"。
// 不存在不算失败（幂等重跑：上一次已删掉）—— 与 blackboard 的删便签口径一致。
// reason 只进日志，说明这一条是被 TTL 还是配额淘汰的。
func removeCandidate(c gcCandidate, projectID, reason string) bool {
	if err := os.Remove(c.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("artifact: gc failed to remove artifact",
			"project_id", projectID, "artifact_id", c.id, "reason", reason, "error", err)
		return false
	}
	slog.Debug("artifact: gc removed artifact", "project_id", projectID, "artifact_id", c.id, "reason", reason)
	return true
}
