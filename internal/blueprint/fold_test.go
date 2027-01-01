package blueprint

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var foldNow = time.Date(2026, 10, 19, 9, 0, 0, 0, time.UTC)

func foldFixture(t *testing.T) (storeRoot string, snap *Snapshot, evidence map[string]bool) {
	t.Helper()
	project := t.TempDir()
	write(t, project, "go.mod", "module example.com/x\n\ngo 1.25\n")
	write(t, project, "internal/a/a.go", "package a\n\nfunc Foo() {}\n")
	for i := 0; i < 41; i++ {
		write(t, project, fmt.Sprintf("internal/a/fill%02d.go", i), "package a\n")
	}
	write(t, project, "internal/b/b.go", "package b\n\nimport \"example.com/x/internal/a\"\n\nvar _ = a.Foo\n")
	write(t, project, "internal/other/o.go", "package other\n")

	snap, err := Scan(project, DefaultOptions())
	if err != nil {
		t.Fatalf("夹具扫描失败: %v", err)
	}
	for _, want := range []string{"internal/a", "internal/b", "internal/other"} {
		if _, ok := snap.moduleByDir(want); !ok {
			t.Fatalf("夹具没把 %q 扫成独立一片（§4.2 把整棵树折成了一片）: leaves=%d", want, len(snap.Leaves))
		}
	}
	if !neighborSet(snap, "internal/b")["internal/a"] {
		t.Fatalf("夹具没造出 internal/b -> internal/a 这条边")
	}
	evidence = map[string]bool{}
	for _, m := range snap.EvidenceModules([]string{"internal/a/a.go"}) {
		evidence[m] = true
	}
	if !evidence["internal/a"] {
		t.Fatalf("证据集没把 internal/a 收进来: %v", evidence)
	}
	if evidence["internal/b"] {
		t.Fatalf("证据集把没读过的片也算进去了: %v", evidence)
	}
	return filepath.Join(t.TempDir(), "blueprint"), snap, evidence
}

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("夹具目录失败: %v", err)
	}
	if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
		t.Fatalf("夹具写入失败: %v", err)
	}
}

func req(items ...FoldItem) FoldRequest {
	return FoldRequest{
		Items: items, Src: "repo_agent@deadbeef", Now: foldNow,
		ProjectID: "proj_1234", ProjectPath: "/somewhere",
		GitSHA: "abc123", GitBranch: "main",
	}
}

func moduleItem(module, field, claim, where string) FoldItem {
	return FoldItem{Section: "modules", Module: module, Field: field, Claim: claim, Where: where}
}

func TestCommitWritesBlueprintFile(t *testing.T) {
	root, snap, ev := foldFixture(t)
	reqCopy := req(moduleItem("internal/a", "purpose", "A owns the thing", "internal/a/a.go:3"))
	reqCopy.Evidence = ev

	res, err := Commit(root, snap, reqCopy)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	if res.Added != 1 || len(res.Rejected) != 0 {
		t.Fatalf("账目不对: %+v rejects=%v", res, res.Rejected)
	}
	data, err := os.ReadFile(DocPath(root))
	if err != nil {
		t.Fatalf("blueprint.md 没落盘: %v", err)
	}
	body := string(data)
	for _, want := range []string{"A owns the thing", "## Modules/internal/a", `"project_id": "proj_1234"`, `"git_sha": "abc123"`, "field:purpose"} {
		if !strings.Contains(body, want) {
			t.Errorf("文档里少了 %q:\n%s", want, body)
		}
	}
	doc, err := Load(root)
	if err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	leaf, ok := snap.moduleByDir("internal/a")
	if !ok || doc.Front.ModuleFingerprints["internal/a"] != leaf.Fingerprint {
		t.Errorf("指纹没记或记错: %+v", doc.Front.ModuleFingerprints)
	}
	if _, err := os.Stat(RevisionsDir(root)); err == nil {
		t.Errorf("首次 fold 就写了 revisions/（没有旧内容可归档）")
	}
}

func TestFoldIsIdempotent(t *testing.T) {
	root, snap, ev := foldFixture(t)
	first := req(moduleItem("internal/a", "purpose", "A owns the thing", "internal/a/a.go"))
	first.Evidence = ev
	if _, err := Commit(root, snap, first); err != nil {
		t.Fatalf("第一次 fold 失败: %v", err)
	}
	before, err := os.ReadFile(DocPath(root))
	if err != nil {
		t.Fatalf("读档失败: %v", err)
	}

	second := req(moduleItem("internal/a", "purpose", "A owns the thing", "internal/a/a.go"))
	second.Evidence = ev
	res, err := Commit(root, snap, second)
	if err != nil {
		t.Fatalf("第二次 fold 失败: %v", err)
	}
	if res.Added != 0 || res.Deduped != 1 {
		t.Errorf("重复提交没走 dedupe 分支: %+v", res)
	}
	after, err := os.ReadFile(DocPath(root))
	if err != nil {
		t.Fatalf("读档失败: %v", err)
	}
	if string(before) != string(after) {
		t.Errorf("同一批原子连 fold 两次改了字节（幂等破了，CAS 重放就不安全）:\n%s\n---\n%s", before, after)
	}
}

func TestFoldOrderIndependent(t *testing.T) {
	left, snap, ev := foldFixture(t)
	right, snap2, ev2 := foldFixture(t)

	a := moduleItem("internal/a", "purpose", "first claim", "internal/a/a.go")
	b := FoldItem{Section: "gotchas", Claim: "second claim", Where: "internal/a/a.go:3"}
	c := moduleItem("internal/a", "data_flow", "third claim", "internal/a/a.go")

	one := req(c, a, b)
	one.Evidence = ev
	two := req(b, a, c)
	two.Evidence = ev2
	if _, err := Commit(left, snap, one); err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	if _, err := Commit(right, snap2, two); err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	x, _ := os.ReadFile(DocPath(left))
	y, _ := os.ReadFile(DocPath(right))
	if string(x) != string(y) {
		t.Errorf("提交顺序影响了产出字节:\n%s\n---\n%s", x, y)
	}
}

func TestFoldCASReplay(t *testing.T) {
	root, snap, ev := foldFixture(t)
	ours := req(moduleItem("internal/a", "purpose", "our claim", "internal/a/a.go"))
	ours.Evidence = ev

	committed := false
	old := commitReReadHook
	commitReReadHook = func(attempt int) {
		if committed || attempt != 0 {
			return
		}
		committed = true
		doc, _, err := LoadForFold(root)
		if err != nil {
			t.Errorf("钩子里读档失败: %v", err)
			return
		}
		if doc == nil {
			doc = EmptyDoc("proj_1234", "/somewhere")

		}
		doc.Body = strings.TrimSpace(doc.Body) +
			"\n## Gotchas\n- (ffff) somebody else wrote this <!--id:ffff where:internal/a/a.go src:other@1 seen:2026-10-19T08:00:00Z state:ok-->\n"
		if err := Save(root, doc); err != nil {
			t.Errorf("钩子里写档失败: %v", err)
		}
	}
	defer func() { commitReReadHook = old }()

	res, err := Commit(root, snap, ours)
	if err != nil {
		t.Fatalf("CAS 应当重放成功，实得: %v", err)
	}
	if res.Added != 1 {
		t.Errorf("重放后自己的条目没落地: %+v", res)
	}
	doc, err := Load(root)
	if err != nil {
		t.Fatalf("读档失败: %v", err)
	}
	body := doc.Body
	if !strings.Contains(body, "somebody else wrote this") {
		t.Errorf("重放把别人那条丢了:\n%s", body)
	}
	if !strings.Contains(body, "our claim") {
		t.Errorf("重放把自己那条弄没了:\n%s", body)
	}
	if n := strings.Count(body, "our claim"); n != 1 {
		t.Errorf("重放复制了同一条原子: %d 次", n)
	}
}

func TestFoldGivesUpAfterTwoConflicts(t *testing.T) {
	root, snap, ev := foldFixture(t)
	r := req(moduleItem("internal/a", "purpose", "will not land", "internal/a/a.go"))
	r.Evidence = ev
	old := commitReReadHook
	n := 0
	commitReReadHook = func(int) {
		doc, _, err := LoadForFold(root)
		if err != nil {
			return
		}
		if doc == nil {
			doc = EmptyDoc("proj_1234", "/somewhere")
		}
		n++
		doc.Body = strings.TrimSpace(doc.Body) + fmt.Sprintf("\n## Gotchas\n- (g%03d) churn <!--id:g%03d where:internal/a/a.go state:ok-->", n, n)
		doc.Front.Folds = n
		_ = Save(root, doc)
	}
	defer func() { commitReReadHook = old }()

	if _, err := Commit(root, snap, r); err == nil {
		t.Errorf("每次重读都被改动，却始终没报冲突")
	}
	doc, _ := Load(root)
	if doc != nil && strings.Contains(doc.Body, "will not land") {
		t.Errorf("放弃本次却还是写了进去")
	}
}

func TestCommitRejectsModuleNeverReadInThisRun(t *testing.T) {
	root, snap, ev := foldFixture(t)
	r := req(
		moduleItem("internal/b", "purpose", "I never opened this module", "internal/b/b.go"),
		moduleItem("internal/nope", "purpose", "this module does not exist", "internal/nope/n.go"),
		moduleItem("internal/a", "purpose", "this one is fine", "internal/a/a.go"),
	)
	r.Evidence = ev
	res, err := Commit(root, snap, r)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	reasons := map[RejectReason]int{}
	for _, rej := range res.Rejected {
		reasons[rej.Reason]++
	}
	if reasons[RejectNoEvidence] != 1 {
		t.Errorf("证据集外模块没被拒收一条: %+v", res.Rejected)
	}
	if reasons[RejectUnknownMod] != 1 {
		t.Errorf("派生集合外模块没被拒收一条: %+v", res.Rejected)
	}
	if res.Added != 1 {
		t.Errorf("合法那条也没落地: %+v", res)
	}
	doc, _ := Load(root)
	if strings.Contains(doc.Body, "never opened") || strings.Contains(doc.Body, "does not exist") {
		t.Errorf("被拒收的散文写进了文档:\n%s", doc.Body)
	}
}

func TestCommitWithoutAnyEvidenceWritesNothing(t *testing.T) {
	root, snap, _ := foldFixture(t)
	r := req(FoldItem{Section: "architecture", Claim: "guessed from the readme", Where: "internal/a/a.go"})
	r.Evidence = map[string]bool{}

	res, err := Commit(root, snap, r)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	if res.Added != 0 || len(res.Rejected) != 1 || res.Rejected[0].Reason != RejectNoReadAtAll {
		t.Errorf("没有一条拒收账目: %+v", res.Rejected)
	}
	if _, err := os.Stat(DocPath(root)); err == nil {
		t.Errorf("一条都没落地却写了文件 —— I18 要求\"没更新\"与\"更新失败\"可区分")
	}
}

func TestEveryRejectionReasonIsAccounted(t *testing.T) {
	root, snap, ev := foldFixture(t)
	long := strings.Repeat("x", MaxClaimRunes+1)
	r := req(
		FoldItem{Section: "nonsense", Claim: "unknown section"},
		FoldItem{Section: "gotchas", Claim: "   "},
		FoldItem{Section: "modules", Module: "internal/a", Claim: "missing field"},
		FoldItem{Section: "modules", Module: "internal/a", Field: "vibes", Claim: "unknown field"},
		FoldItem{Section: "gotchas", Claim: long},
		FoldItem{Section: "modules", Module: "internal/a", Field: "purpose", Claim: "way too long where", Where: long},
		FoldItem{Section: "modules", Module: "internal/a", Field: "purpose", Claim: "borrowed path internal/other/o.go lives elsewhere", Where: "internal/a/a.go"},
	)
	r.Evidence = ev
	res, err := Commit(root, snap, r)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	seen := map[RejectReason]bool{}
	for _, rej := range res.Rejected {
		if rej.Detail == "" {
			t.Errorf("一条拒收没有 detail，人读不出为什么: %+v", rej)
		}
		seen[rej.Reason] = true
	}
	for _, want := range []RejectReason{
		RejectSection, RejectEmptyClaim, RejectModuleField, RejectUnknownField,
		RejectTooLong, RejectPathForeign,
	} {
		if !seen[want] {
			t.Errorf("拒收原因 %q 没被这条夹具触发（I18 要求每种情形各有一条账）", want)
		}
	}
	if res.Added != 0 {
		t.Errorf("全坏的一条都没落地才对: added=%d", res.Added)
	}
}

func TestProsePathMustBelongToModule(t *testing.T) {
	snap, _ := Scan(foldProjectOf(t), DefaultOptions())
	if tok, bad := foreignPath("delegates into internal/a/a.go", "internal/b", snap, nil); bad {
		t.Errorf("邻居模块的路径被判成外来（放行侧失效）: %q", tok)
	}
	if tok, bad := foreignPath("also reads internal/other/o.go", "internal/b", snap, nil); !bad {
		t.Errorf("非邻居、非本片的文件路径被放行了（I14 的承重判据失效）")
	} else if tok != "internal/other/o.go" {
		t.Errorf("报出来的 token 不对: %q", tok)
	}
	if _, bad := foreignPath("see internal/a/a.go", "internal/a", snap, nil); bad {
		t.Errorf("本片自己的文件被判成外来")
	}
}

func foldProjectOf(t *testing.T) string {
	t.Helper()
	_, snap, _ := foldFixture(t)
	return snap.Root
}

func TestStaleAnchorIsWrittenNotRejected(t *testing.T) {
	root, snap, ev := foldFixture(t)
	r := req(
		moduleItem("internal/a", "purpose", "points at a line that is gone", "internal/a/a.go:999"),
		moduleItem("internal/a", "data_flow", "has no anchor at all", ""),
	)
	r.Evidence = ev
	res, err := Commit(root, snap, r)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	if len(res.Rejected) != 0 {
		t.Fatalf("锚点过期被当成拒收了: %+v", res.Rejected)
	}
	if res.Stale != 1 || res.Unanchored != 1 {
		t.Errorf("stale/unanchored 账目不对: %+v", res)
	}
	doc, _ := Load(root)
	if !strings.Contains(doc.Body, "state:stale") || !strings.Contains(doc.Body, "state:unanchored") {
		t.Errorf("状态没落进文档:\n%s", doc.Body)
	}
}

func TestSameFieldOverwriteOnlyWhenNonEmpty(t *testing.T) {
	root, snap, ev := foldFixture(t)
	first := req(moduleItem("internal/a", "purpose", "the original statement", "internal/a/a.go"))
	first.Evidence = ev
	if _, err := Commit(root, snap, first); err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	doc, _ := Load(root)
	before := doc.Body

	second := req(moduleItem("internal/a", "purpose", "a corrected statement", "internal/a/a.go"))
	second.Evidence = ev
	res, err := Commit(root, snap, second)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	if res.Updated != 1 || res.Added != 0 {
		t.Errorf("同字段覆盖没走 updated 分支: %+v", res)
	}
	doc, _ = Load(root)
	if strings.Contains(doc.Body, "the original statement") {
		t.Errorf("新值没覆盖旧值:\n%s", doc.Body)
	}
	if !strings.Contains(doc.Body, "a corrected statement") {
		t.Errorf("新值丢了:\n%s", doc.Body)
	}
	if strings.Count(doc.Body, "## Modules/internal/a") != strings.Count(before, "## Modules/internal/a") {
		t.Errorf("同字段覆盖多出了一个段落（槽位规则破了）")
	}
	third := req(moduleItem("internal/a", "purpose", "  ", "internal/a/a.go"))
	third.Evidence = ev
	res, err = Commit(root, snap, third)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	if res.Added+res.Updated != 0 {
		t.Errorf("空 claim 竟然落地了: %+v", res)
	}
	doc, _ = Load(root)
	if !strings.Contains(doc.Body, "a corrected statement") {
		t.Errorf("空提交把上一次的内容抹掉了:\n%s", doc.Body)
	}
}

func TestSupersedesUnknownIdDropsAccountingNotClaim(t *testing.T) {
	root, snap, ev := foldFixture(t)
	r := req(moduleItem("internal/a", "purpose", "a fresh correct statement", "internal/a/a.go"))
	r.Items[0].Supersedes = []string{"ffff"}
	r.Evidence = ev
	res, err := Commit(root, snap, r)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	if res.DroppedSupersedes != 1 {
		t.Errorf("指认不存在的旧 ID 没记账: %+v", res)
	}
	if res.Added != 1 {
		t.Errorf("新条目被一起丢掉了: %+v", res)
	}
	doc, _ := Load(root)
	if !strings.Contains(doc.Body, "a fresh correct statement") {
		t.Errorf("新条目没写进去:\n%s", doc.Body)
	}
}

func TestSupersedesRemovesOldAtom(t *testing.T) {
	root, snap, ev := foldFixture(t)
	first := req(moduleItem("internal/a", "purpose", "the old statement", "internal/a/a.go"))
	first.Evidence = ev
	if _, err := Commit(root, snap, first); err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	doc, _ := Load(root)
	id := atomIDIn(doc.Body, "the old statement")
	if id == "" {
		t.Fatalf("没找到旧条目的短 ID:\n%s", doc.Body)
	}

	second := req(FoldItem{Section: "gotchas", Claim: "the new statement", Where: "internal/a/a.go", Supersedes: []string{id}})
	second.Evidence = ev
	res, err := Commit(root, snap, second)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	if res.Supersede != 1 {
		t.Errorf("取代没记账: %+v", res)
	}
	doc, _ = Load(root)
	if strings.Contains(doc.Body, "the old statement") {
		t.Errorf("旧条目还活着（矛盾并存）:\n%s", doc.Body)
	}
}

func commitBatches(t *testing.T, root string, snap *Snapshot, ev map[string]bool, items []FoldItem) *FoldResult {
	t.Helper()
	var last FoldResult
	for start := 0; start < len(items); start += MaxSubmitItems {
		end := start + MaxSubmitItems
		if end > len(items) {
			end = len(items)
		}
		r := req(items[start:end]...)
		r.Evidence = ev
		res, err := Commit(root, snap, r)
		if err != nil {
			t.Fatalf("第 %d 批 fold 失败: %v", start/MaxSubmitItems+1, err)
		}
		last = *res
	}
	return &last
}

func TestSectionQuotaEvictsAndAccounts(t *testing.T) {
	root, snap, ev := foldFixture(t)
	var items []FoldItem
	for i := 0; i < MaxAtomsPerSection+5; i++ {
		items = append(items, FoldItem{
			Section: "gotchas",
			Claim:   fmt.Sprintf("gotcha number %02d with distinct text", i),
			Where:   "internal/a/a.go",
		})
	}
	res := commitBatches(t, root, snap, ev, items)
	if res.Evicted != 5 {
		t.Errorf("配额淘汰数 = %d, 要 5", res.Evicted)
	}
	doc, _ := Load(root)
	if doc.Front.Evicted != 5 {
		t.Errorf("front-matter 没留淘汰账目: %d", doc.Front.Evicted)
	}
	blocks, _ := doc.Sections()
	for _, b := range blocks {
		if b.Heading == "Gotchas" && len(b.Atoms) > MaxAtomsPerSection {
			t.Errorf("段里还留着 %d 条，超过配额 %d", len(b.Atoms), MaxAtomsPerSection)
		}
	}
	cover := strings.Join(coverageLines(snap, doc), "\n")
	if !strings.Contains(cover, "evicted 5 atoms") {
		t.Errorf("Coverage 没把淘汰说出来（静默少一片）:\n%s", cover)
	}
}

func TestSectionQuotaEvictsTheRightAtoms(t *testing.T) {
	root, snap, ev := foldFixture(t)
	var items []FoldItem
	for i := 0; i < 38; i++ {
		items = append(items, FoldItem{
			Section: "gotchas",
			Claim:   fmt.Sprintf("solid claim number %02d", i),
			Where:   "internal/a/a.go",
		})
	}
	for i := 0; i < 4; i++ {
		items = append(items, FoldItem{
			Section: "gotchas",
			Claim:   fmt.Sprintf("anchor is gone number %02d", i),
			Where:   "internal/a/vanished.go",
		})
	}
	for i := 0; i < 3; i++ {
		items = append(items, FoldItem{
			Section: "gotchas",
			Claim:   fmt.Sprintf("no anchor at all number %02d", i),
		})
	}
	res := commitBatches(t, root, snap, ev, items)
	if res.Evicted != 5 {
		t.Fatalf("淘汰数 = %d, 要 5（总数 45、配额 40）", res.Evicted)
	}
	doc, _ := Load(root)
	blocks, _ := doc.Sections()
	var kept []Atom
	for _, b := range blocks {
		if b.Heading == "Gotchas" {
			kept = b.Atoms
		}
	}
	if len(kept) != MaxAtomsPerSection {
		t.Fatalf("段里剩 %d 条", len(kept))
	}
	var okKept, unanchoredKept, staleKept int
	for _, a := range kept {
		switch a.State {
		case StateOK:
			okKept++
		case StateUnanchored:
			unanchoredKept++
		case StateStale:
			staleKept++
		}
	}
	if okKept != 38 {
		t.Errorf("ok 条目被挤掉了: 留下 %d, 要 38（配额判据是优先保 ok）", okKept)
	}
	if staleKept != 0 {
		t.Errorf("锚点已失效的条目留了 %d 条，而没锚点的反而被挤掉（state 优先级排反了）", staleKept)
	}
	if unanchoredKept != 2 {
		t.Errorf("unanchored 留下 %d 条, 要 2（40 格 - 38 条 ok）", unanchoredKept)
	}
	if !strings.Contains(doc.Body, "solid claim number 00") {
		t.Errorf("最早写入的 ok 条目被挤掉了（seen 相同时应按 ID 稳定序保留，而不是按写入序）")
	}
}

func atomIDIn(body, claim string) string {
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, claim) {
			rest := strings.TrimPrefix(strings.TrimSpace(line), "- (")
			if id, _, ok := strings.Cut(rest, ")"); ok {
				return id
			}
		}
	}
	return ""
}

func TestSubmissionLimitsAreEnforced(t *testing.T) {
	root, snap, ev := foldFixture(t)

	var items []FoldItem
	for i := 0; i < MaxSubmitItems+2; i++ {
		items = append(items, FoldItem{
			Section: "gotchas", Claim: fmt.Sprintf("claim %02d beyond the cap", i),
			Where:      "internal/a/a.go",
			Supersedes: []string{"a", "b", "c", "d", "e"},
		})
	}
	r := req(items...)
	r.Evidence = ev
	res, err := Commit(root, snap, r)
	if err != nil {
		t.Fatalf("fold 失败: %v", err)
	}
	if res.Added != MaxSubmitItems {
		t.Errorf("落地的条数 = %d, 要恰好 %d（maxItems 没人执行）", res.Added, MaxSubmitItems)
	}
	var overflow int
	for _, rej := range res.Rejected {
		if rej.Reason == RejectOverflow {
			overflow++
		}
	}
	if overflow != 1+MaxSubmitItems {
		t.Errorf("超限账目 = %d, 要 %d（第 9 条一条 + 落地 8 条各一条）", overflow, 1+MaxSubmitItems)
	}
	doc, _ := Load(root)
	if strings.Contains(doc.Body, "claim 09") {
		t.Errorf("第 9 条越界提交还是写进去了:\n%s", doc.Body)
	}
}
