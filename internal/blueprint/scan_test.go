package blueprint

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

//

func fixtureRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("testdata", "tree"))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func mustScan(t *testing.T, root string, o Options) *Snapshot {
	t.Helper()
	snap, err := Scan(root, o)
	if err != nil {
		t.Fatalf("Scan(%q) 意外失败: %v", root, err)
	}
	return snap
}

func leafOf(t *testing.T, snap *Snapshot, dir string) *Leaf {
	t.Helper()
	for i := range snap.Leaves {
		if snap.Leaves[i].Dir == dir {
			return &snap.Leaves[i]
		}
	}
	t.Fatalf("片 %q 不在快照里（有 %d 片）", dir, len(snap.Leaves))
	return nil
}

func TestScanFixtureStructure(t *testing.T) {
	snap := mustScan(t, fixtureRoot(t), DefaultOptions())

	if snap.ModulePath != "example.com/tree" {
		t.Fatalf("ModulePath = %q, 要 %q", snap.ModulePath, "example.com/tree")
	}
	var dirs []string
	for _, l := range snap.Leaves {
		dirs = append(dirs, l.Dir)
	}
	want := []string{".", "alpha", "beta", "big", "chain", "gen", "pyside", "rustside", "tests"}
	if !reflect.DeepEqual(dirs, want) {
		t.Fatalf("片集合 = %v, 要 %v", dirs, want)
	}

	root := leafOf(t, snap, ".")
	if !reflect.DeepEqual(root.Files, []string{"main.go"}) {
		t.Fatalf("根片 Files = %v, 要 [main.go]", root.Files)
	}
	if got := leafOf(t, snap, "alpha").TestsCount; got != 1 {
		t.Fatalf("alpha.TestsCount = %d, 要 1（*_test.go）", got)
	}
	testsLeaf := leafOf(t, snap, "tests")
	if testsLeaf.TestsCount != 1 || !reflect.DeepEqual(testsLeaf.Files, []string{"tests/helpers.go"}) {
		t.Fatalf("tests 片 = %+v, 要 Files=[tests/helpers.go] TestsCount=1（tests/ 段）", testsLeaf)
	}
	if got := leafOf(t, snap, "pyside").TestsCount; got != 1 {
		t.Fatalf("pyside.TestsCount = %d, 要 1（test_*.py）", got)
	}
	gen := leafOf(t, snap, "gen")
	if gen.GeneratedCount != 1 {
		t.Fatalf("gen.GeneratedCount = %d, 要 1", gen.GeneratedCount)
	}
	for _, f := range gen.Files {
		if strings.HasSuffix(f, "gen.go") {
			t.Fatalf("生成物 %q 不得出现在 Files 里", f)
		}
	}
	chain := leafOf(t, snap, "chain")
	if !reflect.DeepEqual(chain.Files, []string{"chain/leaf/leaf.go"}) {
		t.Fatalf("chain 片 Files = %v, 要 [chain/leaf/leaf.go]（折叠）", chain.Files)
	}
	if _, ok := snap.ModuleOf("chain/leaf/leaf.go"); !ok {
		t.Fatalf("ModuleOf(chain/leaf/leaf.go) 未命中 chain 片的覆盖")
	}
	big := leafOf(t, snap, "big")
	if !big.Oversize || big.FilesTotal != 45 || big.OmittedFiles != 21 || len(big.Files) != 24 {
		t.Fatalf("big 片截断形状错: over=%v total=%d omit=%d len=%d",
			big.Oversize, big.FilesTotal, big.OmittedFiles, len(big.Files))
	}
	if got := big.LangHistogram["go"]; got != 45 {
		t.Fatalf("big.LangHistogram[go] = %d, 要 45", got)
	}
	rs := leafOf(t, snap, "rustside")
	if !reflect.DeepEqual(rs.MissingExtractors, []string{"rust"}) {
		t.Fatalf("rustside.MissingExtractors = %v, 要 [rust]", rs.MissingExtractors)
	}
	if got := leafOf(t, snap, "pyside").LangHistogram["python"]; got != 2 {
		t.Fatalf("pyside.LangHistogram[python] = %d, 要 2", got)
	}
	for i := range snap.Leaves {
		for _, f := range snap.Leaves[i].Files {
			for _, banned := range []string{"node_modules/", "vendor/", ".hidden/", "ignored.js", "extra.go", "x.go"} {
				if strings.Contains(f, banned) {
					t.Fatalf("黑名单内容 %q 出现在片 %q", f, snap.Leaves[i].Dir)
				}
			}
		}
	}
	if snap.OrphanDocs != 0 {
		t.Fatalf("OrphanDocs = %d, 要 0（docs/ 归入根片）", snap.OrphanDocs)
	}
	if snap.Truncated || snap.RejectedSymlinks != 0 {
		t.Fatalf("fixture 不应截断/拒链: truncated=%v symlinks=%d", snap.Truncated, snap.RejectedSymlinks)
	}
}

func TestScanFixtureDocsAndEntries(t *testing.T) {
	snap := mustScan(t, fixtureRoot(t), DefaultOptions())
	root := leafOf(t, snap, ".")

	wantDocs := map[string]int{"go.mod": 1, "json": 1, "makefile": 1, "md": 3, "sh": 1, "toml": 1, "yaml": 1}
	if !reflect.DeepEqual(root.DocsByKind, wantDocs) {
		t.Fatalf("根片 DocsByKind = %v, 要 %v", root.DocsByKind, wantDocs)
	}
	wantEntries := []Entry{
		{Kind: "cargo-bin", Name: "treeapp", Source: SourceManifest},
		{Kind: "go-main", Name: "main", Source: SourceAST},
		{Kind: "node-bin", Name: "treecli", Source: SourceManifest},
		{Kind: "node-main", Name: "index.js", Source: SourceManifest},
		{Kind: "node-script", Name: "build", Source: SourceManifest},
		{Kind: "node-script", Name: "test", Source: SourceManifest},
	}
	if !reflect.DeepEqual(root.Entries, wantEntries) {
		t.Fatalf("根片 Entries = %+v, 要 %+v", root.Entries, wantEntries)
	}
	if root.EntriesTotal != len(wantEntries) {
		t.Fatalf("EntriesTotal = %d, 要 %d", root.EntriesTotal, len(wantEntries))
	}
	wantCmd := CommandFacts{MakeTargets: []string{"build", "test"}, HasBuildSh: true, Source: SourceFilename}
	if !reflect.DeepEqual(snap.Commands, wantCmd) {
		t.Fatalf("Commands = %+v, 要 %+v", snap.Commands, wantCmd)
	}
}

func TestScanFixtureEdges(t *testing.T) {
	snap := mustScan(t, fixtureRoot(t), DefaultOptions())
	root := leafOf(t, snap, ".")
	wantOut := []Edge{
		{From: ".", To: "alpha", Imports: 1, Source: SourceAST},
		{From: ".", To: "beta", Imports: 1, Source: SourceAST},
	}
	if !reflect.DeepEqual(root.EdgesOut, wantOut) || root.EdgesOutTotal != 2 {
		t.Fatalf("根片 EdgesOut = %+v (total %d), 要 %+v (2)", root.EdgesOut, root.EdgesOutTotal, wantOut)
	}
	if root.EdgesInTotal != 0 {
		t.Fatalf("根片 EdgesInTotal = %d, 要 0", root.EdgesInTotal)
	}
	beta := leafOf(t, snap, "beta")
	if beta.EdgesInTotal != 2 {
		t.Fatalf("beta.EdgesInTotal = %d, 要 2（← . 与 ← alpha）", beta.EdgesInTotal)
	}
	var froms []string
	for _, e := range beta.EdgesIn {
		froms = append(froms, e.From)
	}
	if !reflect.DeepEqual(froms, []string{".", "alpha"}) {
		t.Fatalf("beta.EdgesIn 的 From = %v, 要 [. alpha]", froms)
	}
	for i := range snap.Leaves {
		l := &snap.Leaves[i]
		if len(l.Fingerprint) != 64 {
			t.Fatalf("片 %q 指纹长度 %d, 要 64 hex", l.Dir, len(l.Fingerprint))
		}
	}
}

func TestScanMapping(t *testing.T) {
	snap := mustScan(t, fixtureRoot(t), DefaultOptions())
	cases := []struct {
		path string
		want string
		ok   bool
	}{
		{"main.go", ".", true},
		{"alpha/alpha.go", "alpha", true},
		{"chain/anything.go", "chain", true},
		{filepath.Join(fixtureRoot(t), "alpha", "alpha.go"), "alpha", true},

		{"nope/x.go", ".", true},
		{"../outside.go", "", false},
	}
	for _, tc := range cases {
		got, ok := snap.ModuleOf(tc.path)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("ModuleOf(%q) = (%q,%v), 要 (%q,%v)", tc.path, got, ok, tc.want, tc.ok)
		}
	}
	got := snap.EvidenceModules([]string{"main.go", "alpha/alpha.go", "chain/deep.go", "nope/x.go"})
	if want := []string{".", "alpha", "chain"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("EvidenceModules = %v, 要 %v", got, want)
	}
}

func TestScanDeterministic(t *testing.T) {
	root := fixtureRoot(t)
	a := mustScan(t, root, DefaultOptions())
	b := mustScan(t, root, DefaultOptions())
	if !reflect.DeepEqual(a, b) {
		t.Fatal("两次扫描同一 fixture 结果不一致 —— 违反确定性")
	}
}

func TestScanRefusesSymlinkedDir(t *testing.T) {
	tmp := t.TempDir()
	writeFile := func(name, content string) {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("go.mod", "module tmp\n")

	if err := os.MkdirAll(filepath.Join(tmp, "realdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(filepath.Join("realdir", "real.go"), "package realdir\n")
	if err := os.Symlink("/", filepath.Join(tmp, "rootlink")); err != nil {

		t.Fatal(err)
	}
	if err := os.Symlink("realdir", filepath.Join(tmp, "dirlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("realdir", "real.go"), filepath.Join(tmp, "impostor.go")); err != nil {
		t.Fatal(err)
	}
	snap := mustScan(t, tmp, DefaultOptions())
	if snap.RejectedSymlinks != 3 {
		t.Fatalf("RejectedSymlinks = %d, 要 3（rootlink + dirlink + impostor.go）", snap.RejectedSymlinks)
	}
	root := leafOf(t, snap, ".")
	if !reflect.DeepEqual(root.Files, []string{filepath.Join("realdir", "real.go")}) {
		t.Fatalf("根片 Files = %v, 要 [realdir/real.go] —— 符号链接条目不得进入文件列表（I6）", root.Files)
	}
	for i := range snap.Leaves {
		for _, f := range snap.Leaves[i].Files {
			if f == "impostor.go" || strings.HasPrefix(f, "dirlink") || strings.HasPrefix(f, "rootlink") {
				t.Fatalf("符号链接 %q 不得进入片 %q（I6）", f, snap.Leaves[i].Dir)
			}
		}
	}
}

func TestScanSkipsSubmoduleAtDirLevel(t *testing.T) {
	tmp := t.TempDir()
	writeFile := func(name, content string) {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("go.mod", "module tmp\n")
	writeFile(".gitmodules", "[submodule \"lib\"]\n\tpath = vendored-lib\n\turl = https://example.com/lib.git\n"+
		"[submodule \"ghost\"]\n\tpath = ghost-lib\n\turl = https://example.com/ghost.git\n")
	writeFile("main.go", "package main\n")
	if err := os.MkdirAll(filepath.Join(tmp, "vendored-lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(filepath.Join("vendored-lib", "lib.go"), "package lib\n")

	snap := mustScan(t, tmp, DefaultOptions())
	if len(snap.Leaves) != 2 {
		t.Fatalf("片数 = %d, 要 2（根片 + submodule 片；ghost-lib 磁盘上不存在，不做假片）", len(snap.Leaves))
	}
	sub := leafOf(t, snap, "vendored-lib")
	if !sub.Submodule || len(sub.Files) != 0 {
		t.Fatalf("vendored-lib 应是整片 submodule leaf（Files 恒空）: %+v", sub)
	}
	root := leafOf(t, snap, ".")
	for _, f := range root.Files {
		if strings.HasPrefix(f, "vendored-lib/") {
			t.Fatalf("submodule 内容 %q 不得进入根片（目录分支跳过失效）", f)
		}
	}
	for i := range snap.Leaves {
		if snap.Leaves[i].Dir == "ghost-lib" {
			t.Fatal("ghost-lib 未在磁盘上出现，不得 emit leaf")
		}
	}
}

func TestScanBudgetTruncation(t *testing.T) {
	snap := mustScan(t, fixtureRoot(t), Options{MaxEntries: 10})
	if !snap.Truncated || snap.TruncReason != "entries" || snap.TruncAt == "" {
		t.Fatalf("超预算必须标 TRUNC 并给出截断点: truncated=%v reason=%q at=%q",
			snap.Truncated, snap.TruncReason, snap.TruncAt)
	}
}
