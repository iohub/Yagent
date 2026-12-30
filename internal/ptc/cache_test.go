package ptc

import (
	"os"
	"testing"
)

func TestReadStateMissingReturnsNilNil(t *testing.T) {
	testRoot(t)
	p, err := Resolve(testProject, "inventory")
	if err != nil {
		t.Fatalf("Resolve：%v", err)
	}
	st, err := ReadState(p)
	if st != nil || err != nil {
		t.Errorf("state 不存在应返回 (nil, nil)，得到 (%+v, %v)", st, err)
	}
}

func TestWriteReadStateRoundTrip(t *testing.T) {
	testRoot(t)
	p, err := Resolve(testProject, "inventory")
	if err != nil {
		t.Fatalf("Resolve：%v", err)
	}
	want := &State{
		SHA256:     "abc123",
		CacheKey:   "ck",
		CheckOK:    true,
		LastRun:    &RunStats{ToolCalls: 2, DistinctTools: 1, WallMS: 7},
		FailStreak: 0,
		UpdatedAt:  "2026-01-01T00:00:00Z",
	}
	if err := WriteState(p, want); err != nil {
		t.Fatalf("WriteState：%v", err)
	}
	st, err := ReadState(p)
	if err != nil {
		t.Fatalf("ReadState：%v", err)
	}
	if st == nil || st.SHA256 != "abc123" || st.CacheKey != "ck" || !st.CheckOK {
		t.Errorf("state 回读不对：%+v", st)
	}
	if st.LastRun == nil || st.LastRun.ToolCalls != 2 || st.LastRun.WallMS != 7 {
		t.Errorf("LastRun 没回读出来：%+v", st.LastRun)
	}
	fi, statErr := os.Lstat(p.State)
	if statErr != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("state.json 权限应为 0600，得到 %v / %v", fi.Mode().Perm(), statErr)
	}
}

func TestReadStateCorruptIsCacheMiss(t *testing.T) {
	testRoot(t)
	p, err := Resolve(testProject, "inventory")
	if err != nil {
		t.Fatalf("Resolve：%v", err)
	}
	if err := os.WriteFile(p.State, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("写坏 state：%v", err)
	}
	st, err := ReadState(p)
	if st != nil || err != nil {
		t.Errorf("坏 JSON 应当成没有缓存（nil, nil），得到 (%+v, %v)", st, err)
	}
}

func TestStateCacheFresh(t *testing.T) {
	if StateCacheFresh(nil, "k") {
		t.Errorf("nil state 不该 fresh")
	}
	st := &State{CheckOK: true, CacheKey: "k"}
	if !StateCacheFresh(st, "k") {
		t.Errorf("同 cache_key 且 CheckOK 应当 fresh")
	}
	if StateCacheFresh(st, "other") {
		t.Errorf("cache_key 不同不该 fresh")
	}
	if StateCacheFresh(&State{CheckOK: false, CacheKey: "k"}, "k") {
		t.Errorf("上次校验失败不该当缓存用")
	}
	if StateCacheFresh(&State{CheckOK: true, CacheKey: ""}, "") {
		t.Errorf("空 cache_key 不该 fresh")
	}
}
