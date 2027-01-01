package blueprint

import (
	"testing"
	"time"
)

func foreignPathFixture(t *testing.T) (storeRoot string, snap *Snapshot, fs *AnchorChecker) {
	t.Helper()
	storeRoot, snap, _ = foldFixture(t)
	project := snap.Root
	write(t, project, "internal/b/a.go", "package b\n\nfunc Same() {}\n")
	return storeRoot, snap, NewAnchorChecker(project)
}

func TestProseSlashListIsNotAPathAssertion(t *testing.T) {
	_, snap, fs := foreignPathFixture(t)
	claims := []string{
		"Spec 结构体包含 Name/Brief/Effect/Frequency/Mutates/Serial/Available/Describe/Build 等字段",
		"Surface 支持 Cold/Hot 分级 deferred schema",
	}
	for _, claim := range claims {
		if tok, bad := foreignPath(claim, "internal/a", snap, fs); bad {
			t.Errorf("标识符列表被判成外来路径: token=%q claim=%q", tok, claim)
		}
	}
}

func TestProseShortenedPathsResolveToRealOwner(t *testing.T) {
	_, snap, fs := foreignPathFixture(t)
	accept := []struct{ claim, module string }{
		{"other/o.go 是唯一没被依赖的片", "internal/other"},
		{"b.go 里声明了入口", "internal/b"},
		{"a.go 与 b.go 之间只有一条边", "internal/b"},
	}
	for _, c := range accept {
		if tok, bad := foreignPath(c.claim, c.module, snap, fs); bad {
			t.Errorf("真属于本片/邻居的短路径被拒收: token=%q module=%s", tok, c.module)
		}
	}
	if tok, bad := foreignPath("顺路看一眼 other/o.go", "internal/b", snap, fs); !bad {
		t.Errorf("裸文件名指向别处却放行了（I14 真阳性失效）: %q", tok)
	} else if tok != "other/o.go" {
		t.Errorf("报名不对: %q", tok)
	}
}

func TestProseAmbiguousBareNameIsNotJudged(t *testing.T) {
	_, snap, fs := foreignPathFixture(t)
	if tok, bad := foreignPath("a.go 里写着阈值", "internal/other", snap, fs); bad {
		t.Errorf("同名多处的裸文件名被判成外来: token=%q", tok)
	}
}

func TestProseInventedPathLeavesExistenceToAnchorCheck(t *testing.T) {
	_, snap, fs := foreignPathFixture(t)
	if tok, bad := foreignPath("见 internal/ghost/ghost.go", "internal/a", snap, fs); bad {
		t.Errorf("无法归属也不存在的路径被判成外来（I14 管不着存在性）: token=%q", tok)
	}
	if got := fs.Check("internal/ghost/ghost.go").State; got != StateStale {
		t.Errorf("凭空路径作为 where 时应判 stale，实际 %q", got)
	}
}

func TestCommitAcceptsProductionShapedProse(t *testing.T) {
	storeRoot, snap, _ := foreignPathFixture(t)
	items := []FoldItem{
		{Section: "modules", Module: "internal/a", Field: "purpose",
			Claim: "Spec 结构体包含 Name/Brief/Effect/Frequency/Mutates/Serial/Available/Describe/Build 等字段，registry 为进程级单一注册表",
			Where: "internal/a/a.go"},
		{Section: "modules", Module: "internal/b", Field: "purpose",
			Claim: "支持 Cold/Hot 分级 deferred schema，声明在 b.go",
			Where: "internal/b/b.go"},
	}
	res, err := Commit(storeRoot, snap, FoldRequest{
		Items: items, Src: "repo_agent@prose", Now: time.Now().UTC(),
		Evidence:  map[string]bool{"internal/a": true, "internal/b": true},
		ProjectID: "probe", ProjectPath: snap.Root,
	})
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	for _, rej := range res.Rejected {
		t.Errorf("生产形态的散文不该被拒收: reason=%s module=%s detail=%s", rej.Reason, rej.Module, rej.Detail)
	}
	if res.Added != 2 {
		t.Errorf("两条都该落地: added=%d noop=%v", res.Added, res.NoOp)
	}
	if res.NoOp {
		t.Errorf("fold 过了就不该判成 NoOp")
	}
}
