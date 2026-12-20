package store

import (
	"path/filepath"
	"testing"
)

// The queue puts photos never checked (with their current content) first,
// then those checked longest ago, and moves past a cursor; a check records
// whether the content matched; a photo indexed again with new content is
// unchecked again.
func TestFixityQueue(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var rs []*Result
	for i, p := range []string{"/a/1.jpg", "/a/2.jpg", "/b/3.jpg", "/a/4.jpg"} {
		fp := []string{"fp1", "fp2", "fp1", "fp4"}[i] // 1 and 3: one content, two copies
		rs = append(rs, &Result{Photo: Photo{Path: p, Size: 1, MTime: 1, Fingerprint: fp, Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	id := func(i int) int64 { return rs[i].Photo.ID }
	q, err := st.VerifyQueue("", 1<<40, ToVerify{}, 10)
	if err != nil || len(q) != 4 || q[0].ID != id(0) {
		t.Fatalf("%+v %v", q, err)
	}
	st.RecordFixity(id(0), "fp1", "")
	st.RecordFixity(id(1), "fp2", "something else")
	q, _ = st.VerifyQueue("", 1<<40, ToVerify{}, 10)
	if q[0].ID != id(2) || q[1].ID != id(3) {
		t.Fatalf("never checked first: %+v", q)
	}
	// past a cursor
	if next, _ := st.VerifyQueue("", 1<<40, q[1], 10); len(next) != 2 || next[0].ID == id(2) || next[0].ID == id(3) {
		t.Fatalf("after the cursor: %+v", next)
	}
	if q, _ := st.VerifyQueue("/a", 1<<40, ToVerify{}, 10); len(q) != 3 {
		t.Fatalf("below /a: %+v", q)
	}
	// those checked since a run began are not listed to it again
	if q, _ := st.VerifyQueue("", 1, ToVerify{}, 10); len(q) != 2 {
		t.Fatalf("before 1: %+v", q)
	}
	if at, ok, _ := st.FixityOf(id(0)); at == 0 || !ok {
		t.Fatalf("checked: %d %v", at, ok)
	}
	if at, ok, _ := st.FixityOf(id(1)); at == 0 || ok {
		t.Fatalf("failed: %d %v", at, ok)
	}
	if fs, _ := st.FixityFailures(10); len(fs) != 1 || fs[0].ID != id(1) {
		t.Fatalf("failures: %+v", fs)
	}
	s, err := st.FixityStatusOf("")
	if err != nil || s.Photos != 4 || s.Checked != 2 || s.Failed != 1 || s.OneCopy != 2 || s.Checked7 != 2 || s.Since == 0 {
		t.Fatalf("status: %+v %v", s, err)
	}
	if s, _ := st.FixityStatusOf("/b"); s.Photos != 1 || s.Checked != 0 || s.OneCopy != 0 {
		t.Fatalf("status of /b: %+v", s)
	}
	// indexed again with new content: unchecked, and no longer failed
	again := &Result{Photo: Photo{Path: "/a/2.jpg", Size: 2, MTime: 2, Fingerprint: "fp2b", Version: SchemaVersion}}
	st.Save([]*Result{again})
	if at, _, _ := st.FixityOf(id(1)); at != 0 {
		t.Fatal("new content counts as checked")
	}
	if fs, _ := st.FixityFailures(10); len(fs) != 0 {
		t.Fatalf("failures after re-indexing: %+v", fs)
	}
	if c, _ := st.CopiesOf(id(0)); len(c) != 1 || c[0] != "/b/3.jpg" {
		t.Fatalf("copies: %v", c)
	}
}

// The copies filter: photos with no other copy, or with one, also with
// alike shots stacked (the condition is used inside the stacking subquery,
// where it must be judged on the stack's top, not on the frame).
func TestCopiesFilter(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var rs []*Result
	for i, fp := range []string{"x", "w", "y", "x"} { // d shares a's content
		rs = append(rs, &Result{Photo: Photo{Path: "/c/" + string(rune('a'+i)) + ".jpg", Size: 1, MTime: 1, Fingerprint: fp, Overall: float64(10 - i), Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	// d is a frame stacked under c
	st.DB.Exec(`UPDATE photos SET stack_top = ?, stack_size = 2 WHERE id = ?`, rs[2].Photo.ID, rs[2].Photo.ID)
	st.DB.Exec(`UPDATE photos SET stack_top = ?, stack_size = 2, stacked = 1 WHERE id = ?`, rs[2].Photo.ID, rs[3].Photo.ID)
	for _, c := range []struct {
		copies  string
		stacked bool
		want    int
	}{{"one", false, 2}, {"many", false, 2}, {"", false, 4}, {"one", true, 2},
		// d matches, its top c does not: d shows for it
		{"many", true, 2}} {
		ps, _, _, err := st.BrowsePage(Filter{Copies: c.copies, Stacked: c.stacked, Limit: 10})
		if err != nil || len(ps) != c.want {
			t.Errorf("copies %q stacked %v: %d photos (%v), want %d", c.copies, c.stacked, len(ps), err, c.want)
		}
	}
}
