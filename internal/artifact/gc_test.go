package artifact

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// gcID 生成一个「age 之前创建」的合法 artifact ID。
// GC 的 TTL 判据是 ID 前缀里的 UTC 时间戳，所以造老/新 artifact 只要改 ID 即可。
func gcID(age time.Duration, suffix string) string {
	return time.Now().UTC().Add(-age).Format(artifactIDTimeLayout) + "-" + suffix
}

// gcFixtureFile 返回某 projectID 下某 id 的落盘路径。
func gcFixtureFile(t *testing.T, s *Store, projectID, name string) string {
	t.Helper()
	return filepath.Join(s.root, projectID, name)
}

// mustNotExist 断言文件已被删除。
func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s 仍然存在（err=%v），期望已被 GC 删除", path, err)
	}
}

// mustStillExist 断言文件还在（GC 不该动它）。
func mustStillExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("%s 被删掉了（err=%v），期望保留", path, err)
	}
}

// TestGCZeroAndNegativeOptionsAreNoop：零值 / 负值 = 不做，一件都不删（默认不启用删除）。
func TestGCZeroAndNegativeOptionsAreNoop(t *testing.T) {
	cases := []struct {
		name string
		opts GCOptions
	}{
		{"zero", GCOptions{}},
		{"negative", GCOptions{TTL: -time.Hour, MaxFilesPerProject: -1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := mustDefaultStore(t)
			old := gcID(1000*time.Hour, "aaaaaaaa")
			writeListFixture(t, s, "p", old)
			path := gcFixtureFile(t, s, "p", old+".json")

			removed, err := GC(tc.opts)
			if err != nil {
				t.Fatalf("GC: %v", err)
			}
			if removed != 0 {
				t.Errorf("removed = %d, want 0（零值/负值必须一件都不删）", removed)
			}
			mustStillExist(t, path)
		})
	}
}

// TestGCTTLRemovesOnlyExpired：过期的删、没过期的留，计数正确。
func TestGCTTLRemovesOnlyExpired(t *testing.T) {
	s := mustDefaultStore(t)
	old := gcID(48*time.Hour, "aaaaaaaa")
	fresh := gcID(time.Minute, "bbbbbbbb")
	writeListFixture(t, s, "p", old)
	writeListFixture(t, s, "p", fresh) // 后写：project 目录 mtime 因此是"刚刚"

	removed, err := GC(GCOptions{TTL: 24 * time.Hour})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	mustNotExist(t, gcFixtureFile(t, s, "p", old+".json"))
	mustStillExist(t, gcFixtureFile(t, s, "p", fresh+".json"))
}

// TestGCTTLUsesArtifactCreatedTimeNotFileMtime：TTL 只看 artifact 自身的创建时间（ID 时间戳），
// 与文件 mtime、项目目录 mtime 都无关 —— 把 mtime 反着设一遍，结论不能变。
func TestGCTTLUsesArtifactCreatedTimeNotFileMtime(t *testing.T) {
	s := mustDefaultStore(t)
	// 老的 ID + 刚刚的 mtime：仍然是"过期"，要删。
	old := gcID(48*time.Hour, "aaaaaaaa")
	// 新的 ID + 很久以前的 mtime：仍然"没过期"，要留。
	fresh := gcID(time.Minute, "bbbbbbbb")
	writeListFixture(t, s, "p", old)
	writeListFixture(t, s, "p", fresh)

	freshPath := gcFixtureFile(t, s, "p", fresh+".json")
	stale := time.Now().Add(-1000 * time.Hour)
	if err := os.Chtimes(freshPath, stale, stale); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	removed, err := GC(GCOptions{TTL: 24 * time.Hour})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1（mtime 不该影响判据）", removed)
	}
	mustNotExist(t, gcFixtureFile(t, s, "p", old+".json"))
	mustStillExist(t, freshPath)
}

// TestGCTTLFallsBackToFrontMatterWhenIDHasNoTime：ID 时间戳解析失败时回退 front-matter.created_at
// （而不是直接拿 mtime 说事）。
func TestGCTTLFallsBackToFrontMatterWhenIDHasNoTime(t *testing.T) {
	s := mustDefaultStore(t)
	// 名字过 idPattern，但不是合法时间戳：timeFromArtifactID 会失败。
	const weird = "99999999-999999-aaaaaaaa"
	if err := s.write("p", Artifact{
		ID:        weird,
		Agent:     "coding",
		Summary:   "s",
		FullText:  "body",
		CreatedAt: time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	path := gcFixtureFile(t, s, "p", weird+".json")

	removed, err := GC(GCOptions{TTL: 24 * time.Hour})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1（front-matter.created_at 显示它已过期）", removed)
	}
	mustNotExist(t, path)
}

// TestGCTTLFallsBackToFileMtimeForBrokenArtifact：坏文件（front-matter 解不开）也有时间可判 ——
// 回退 mtime，坏文件不会因此永远赖在盘上；同时它不阻塞整轮清理。
func TestGCTTLFallsBackToFileMtimeForBrokenArtifact(t *testing.T) {
	s := mustDefaultStore(t)
	healthy := gcID(48*time.Hour, "bbbbbbbb")
	writeListFixture(t, s, "p", healthy)

	dir := filepath.Join(s.root, "p")
	broken := gcID(48*time.Hour, "aaaaaaaa")
	brokenPath := filepath.Join(dir, broken+".json")
	if err := os.WriteFile(brokenPath, []byte("---\nnot json\n---\nbody"), 0o600); err != nil {
		t.Fatalf("write broken: %v", err)
	}

	removed, err := GC(GCOptions{TTL: 24 * time.Hour})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	// 两份的 ID 时间戳都已过期 → 两份都删（坏文件不因"解不开"而豁免）。
	if removed != 2 {
		t.Errorf("removed = %d, want 2", removed)
	}
	mustNotExist(t, brokenPath)
	mustNotExist(t, filepath.Join(dir, healthy+".json"))
}

// TestGCQuotaRemovesOldest：超配额时按文件名升序（= 时间序）删最旧的，保留最新的 N 份。
func TestGCQuotaRemovesOldest(t *testing.T) {
	s := mustDefaultStore(t)
	ids := []string{
		gcID(50*time.Hour, "aaaaaaaa"),
		gcID(40*time.Hour, "bbbbbbbb"),
		gcID(30*time.Hour, "cccccccc"),
		gcID(20*time.Hour, "dddddddd"),
		gcID(10*time.Hour, "eeeeeeee"),
	}
	for _, id := range ids {
		writeListFixture(t, s, "p", id)
	}

	removed, err := GC(GCOptions{MaxFilesPerProject: 2})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if removed != 3 {
		t.Fatalf("removed = %d, want 3", removed)
	}
	for i, id := range ids {
		path := gcFixtureFile(t, s, "p", id+".json")
		if i < 3 {
			mustNotExist(t, path)
		} else {
			mustStillExist(t, path)
		}
	}
}

// TestGCQuotaPerProjectIsIndependent：配额是"每项目"的，一个项目删满了不影响另一个项目。
func TestGCQuotaPerProjectIsIndependent(t *testing.T) {
	s := mustDefaultStore(t)
	ids := []string{
		gcID(30*time.Hour, "aaaaaaaa"),
		gcID(20*time.Hour, "bbbbbbbb"),
		gcID(10*time.Hour, "cccccccc"),
	}
	for _, pid := range []string{"p1", "p2"} {
		for _, id := range ids {
			writeListFixture(t, s, pid, id)
		}
	}

	removed, err := GC(GCOptions{MaxFilesPerProject: 1})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if removed != 4 {
		t.Fatalf("removed = %d, want 4（两个项目各删 2）", removed)
	}
	for _, pid := range []string{"p1", "p2"} {
		for i, id := range ids {
			path := gcFixtureFile(t, s, pid, id+".json")
			if i == 2 {
				mustStillExist(t, path)
			} else {
				mustNotExist(t, path)
			}
		}
	}
}

// TestGCTTLAndQuotaCombined：TTL 与配额同时生效 —— TTL 先删掉过期的，
// 剩下的再按配额收紧（这里剩 3 份、配额 1 ⇒ 再删 2，合计 3）。
func TestGCTTLAndQuotaCombined(t *testing.T) {
	s := mustDefaultStore(t)
	expired := []string{
		gcID(100*time.Hour, "aaaaaaaa"),
		gcID(90*time.Hour, "bbbbbbbb"),
	}
	alive := []string{
		gcID(5*time.Hour, "cccccccc"),
		gcID(4*time.Hour, "dddddddd"),
		gcID(3*time.Hour, "eeeeeeee"),
	}
	for _, id := range append(append([]string{}, expired...), alive...) {
		writeListFixture(t, s, "p", id)
	}

	removed, err := GC(GCOptions{TTL: 24 * time.Hour, MaxFilesPerProject: 1})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if removed != 4 {
		t.Fatalf("removed = %d, want 4（2 份 TTL + 2 份配额）", removed)
	}
	for _, id := range expired {
		mustNotExist(t, gcFixtureFile(t, s, "p", id+".json"))
	}
	for i, id := range alive {
		path := gcFixtureFile(t, s, "p", id+".json")
		if i == len(alive)-1 {
			mustStillExist(t, path)
		} else {
			mustNotExist(t, path)
		}
	}
}

// TestGCIdempotent：跑第二遍什么都不删，结果稳定。
func TestGCIdempotent(t *testing.T) {
	s := mustDefaultStore(t)
	for _, id := range []string{
		gcID(30*time.Hour, "aaaaaaaa"),
		gcID(20*time.Hour, "bbbbbbbb"),
		gcID(10*time.Hour, "cccccccc"),
	} {
		writeListFixture(t, s, "p", id)
	}
	opts := GCOptions{TTL: 24 * time.Hour, MaxFilesPerProject: 1}

	first, err := GC(opts)
	if err != nil {
		t.Fatalf("第一次 GC: %v", err)
	}
	if first != 2 {
		t.Fatalf("第一次 removed = %d, want 2", first)
	}
	second, err := GC(opts)
	if err != nil {
		t.Fatalf("第二次 GC: %v", err)
	}
	if second != 0 {
		t.Errorf("第二次 removed = %d, want 0（幂等）", second)
	}
	// 只剩最新那一份（20h 那份被配额删掉，10h 那份留下）。
	mustStillExist(t, gcFixtureFile(t, s, "p", gcID(10*time.Hour, "cccccccc")+".json"))
	mustNotExist(t, gcFixtureFile(t, s, "p", gcID(20*time.Hour, "bbbbbbbb")+".json"))
}

// TestGCSkipsSymlinkFiles：symlink 一律不碰（哪怕它的名字是合法 artifact ID），
// 也不计入配额 —— 更不会顺着链接把别处的目标文件删掉。
func TestGCSkipsSymlinkFiles(t *testing.T) {
	s := mustDefaultStore(t)
	// 目标文件放在另一个目录里：如果 GC 跟随 symlink 把它删了，这条会红。
	outside := filepath.Join(t.TempDir(), "precious.json")
	if err := os.WriteFile(outside, []byte("do not delete me"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}

	real := gcID(20*time.Hour, "bbbbbbbb")
	writeListFixture(t, s, "p", real)

	linkDir := gcFixtureFile(t, s, "p", gcID(50*time.Hour, "aaaaaaaa")+".json")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	removed, err := GC(GCOptions{TTL: 10 * time.Hour, MaxFilesPerProject: 1})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	// 只有 real 那一份该被删（ID 已过期）；symlink 既不删也不计数。
	if removed != 1 {
		t.Errorf("removed = %d, want 1", removed)
	}
	if _, err := os.Lstat(linkDir); err != nil {
		t.Errorf("symlink 被删掉了（err=%v），GC 必须跳过 symlink", err)
	}
	if _, err := os.Lstat(outside); err != nil {
		t.Errorf("symlink 指向的目标被删掉了（err=%v）", err)
	}
}

// TestGCSkipsSymlinkedProjectDir：项目目录本身是 symlink 时整个目录不进去。
func TestGCSkipsSymlinkedProjectDir(t *testing.T) {
	s := mustDefaultStore(t)
	realDir := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	old := gcID(1000*time.Hour, "aaaaaaaa")
	victim := filepath.Join(realDir, old+".json")
	if err := os.WriteFile(victim, []byte("x"), 0o600); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	if err := os.Symlink(realDir, filepath.Join(s.root, "p")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	removed, err := GC(GCOptions{TTL: time.Hour, MaxFilesPerProject: 1})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0（symlink 项目目录整个跳过）", removed)
	}
	if _, err := os.Lstat(victim); err != nil {
		t.Errorf("目标目录里的文件被删掉了（err=%v）", err)
	}
}

// TestGCSkipsForeignEntries：项目目录里非 artifact 的东西（非法名、目录、.tmp 残留）
// 一件都不删，也不计入配额。
func TestGCSkipsForeignEntries(t *testing.T) {
	s := mustDefaultStore(t)
	keep := gcID(time.Minute, "bbbbbbbb") // 没过期：TTL 不该碰它，配额也不该（只有它一份）
	writeListFixture(t, s, "p", keep)

	dir := gcFixtureFile(t, s, "p", "")
	foreign := []string{"notes.txt", "readme.md", "foo.json", "x.json.tmp", "20260101-000000-ZZZZZZZZ.json"}
	for _, name := range foreign {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("junk"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	decoyDir := filepath.Join(dir, gcID(1000*time.Hour, "cccccccc")+".json") // 名字合法但是目录
	if err := os.Mkdir(decoyDir, 0o700); err != nil {
		t.Fatalf("mkdir decoy: %v", err)
	}

	removed, err := GC(GCOptions{TTL: time.Hour, MaxFilesPerProject: 1})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0（非 artifact 条目一律不碰）", removed)
	}
	for _, name := range foreign {
		mustStillExist(t, filepath.Join(dir, name))
	}
	mustStillExist(t, decoyDir)
	mustStillExist(t, gcFixtureFile(t, s, "p", keep+".json"))
}

// TestGCSkipsInvalidProjectDirs：根目录下不合 projectID 白名单的目录（含 '_' 以外的脏字符）
// 与前缀文件一概不动，只有合法 projectID 目录内的文件才参与清理。
func TestGCSkipsInvalidProjectDirs(t *testing.T) {
	s := mustDefaultStore(t)
	old := gcID(1000*time.Hour, "aaaaaaaa")

	var victims []string
	for _, name := range []string{"bad-name", "a.b", "has space"} {
		dir := filepath.Join(s.root, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		path := filepath.Join(dir, old+".json")
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		victims = append(victims, path)
	}
	// 根目录下的散落文件（名字合法但不是目录）：不碰也不报错。
	stray := filepath.Join(s.root, "valid_project")
	if err := os.WriteFile(stray, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write stray: %v", err)
	}
	// 合法项目目录里的一份过期 artifact：这才是唯一该被删的。
	writeListFixture(t, s, "good_project", old)
	good := gcFixtureFile(t, s, "good_project", old+".json")

	removed, err := GC(GCOptions{TTL: time.Hour})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1（只有合法项目目录里那一份）", removed)
	}
	mustNotExist(t, good)
	for _, path := range victims {
		mustStillExist(t, path)
	}
	mustStillExist(t, stray)
}

// TestGCMissingRootIsNotAnError：根目录还不存在（从没落过 artifact）不算错误。
func TestGCMissingRootIsNotAnError(t *testing.T) {
	s := mustDefaultStore(t)
	if err := os.RemoveAll(s.root); err != nil {
		t.Fatalf("remove root: %v", err)
	}
	removed, err := GC(GCOptions{TTL: time.Hour, MaxFilesPerProject: 1})
	if err != nil {
		t.Fatalf("GC on a missing root returned error: %v", err)
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0", removed)
	}
}

// TestGCRootIsAFileIsAnError：根目录不是目录（配置指错）才返回 error —— 这是唯一
// 会往外抛错的形态，由调用方 slog.Warn 掉，不阻塞启动。
func TestGCRootIsAFileIsAnError(t *testing.T) {
	root := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(root, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	t.Setenv("YAGENT_ARTIFACT_ROOT", root)

	removed, err := GC(GCOptions{TTL: time.Hour})
	if err == nil {
		t.Fatal("GC with a file as root = nil error, want read-root error")
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0", removed)
	}
}

// TestGCRemovedCountMatchesDisk：删除计数与磁盘实际变化一致（跨多个项目累加）。
func TestGCRemovedCountMatchesDisk(t *testing.T) {
	s := mustDefaultStore(t)
	var all []string
	for _, pid := range []string{"p1", "p2", "p3"} {
		for i, age := range []time.Duration{50 * time.Hour, 40 * time.Hour, 30 * time.Hour} {
			id := gcID(age, []string{"aaaaaaaa", "bbbbbbbb", "cccccccc"}[i])
			writeListFixture(t, s, pid, id)
			all = append(all, gcFixtureFile(t, s, pid, id+".json"))
		}
	}
	before := len(all)

	removed, err := GC(GCOptions{TTL: 100 * time.Hour, MaxFilesPerProject: 1})
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	left := 0
	for _, path := range all {
		if _, err := os.Lstat(path); err == nil {
			left++
		}
	}
	if left != before-removed {
		t.Errorf("removed = %d, 盘上剩 %d 份（原有 %d）—— 计数与实际不符", removed, left, before)
	}
	if left != 3 {
		t.Errorf("盘上剩 %d 份, want 3（每个项目留 1 份最新的）", left)
	}
}
