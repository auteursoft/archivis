package store

import (
	"fmt"
	"path/filepath"
	"strings"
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
		fp := []string{full('1'), full('2'), full('1'), full('4')}[i] // 1 and 3: one content, two copies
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
	st.RecordFixity(id(0), full('1'), "")
	st.RecordFixity(id(1), full('2'), "something else")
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
	for i, fp := range []string{full('x'), full('w'), full('y'), full('x')} { // d shares a's content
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

// full is a whole-content fingerprint (32 digits) of one character.
func full(c byte) string { return strings.Repeat(string(c), 32) }

// An old size-and-edges fingerprint (24 digits) shared by two photos does
// not show they are copies: other pictures can share it. Such photos count
// as having no other copy, in the filter, the status and the copies listed.
func TestCopiesNotByLegacyFingerprint(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	legacy := strings.Repeat("e", 24)
	var rs []*Result
	for i, fp := range []string{legacy, legacy, full('a'), full('a'), full('b')} {
		rs = append(rs, &Result{Photo: Photo{Path: fmt.Sprintf("/l/%d.jpg", i), Size: 1, MTime: 1, Fingerprint: fp, Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	count := func(c string) int {
		n, err := st.FilterCount(Filter{Copies: c})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if one, many := count("one"), count("many"); one != 3 || many != 2 {
		t.Fatalf("one %d (want the 2 legacy and b), many %d (want the a pair)", one, many)
	}
	if s, _ := st.FixityStatusOf(""); s.OneCopy != 3 {
		t.Fatalf("one copy: %d", s.OneCopy)
	}
	if c, _ := st.CopiesOf(rs[0].Photo.ID); len(c) != 0 {
		t.Fatalf("legacy copies listed: %v", c)
	}
	if c, _ := st.CopiesOf(rs[2].Photo.ID); len(c) != 1 {
		t.Fatalf("copies of a: %v", c)
	}
}

// Failures below a folder are found among all of them, not among the
// latest few of the whole catalogue.
func TestFixityFailuresUnder(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "u.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var rs []*Result
	for i, p := range []string{"/in/a.jpg", "/out/b.jpg", "/out/c.jpg"} {
		rs = append(rs, &Result{Photo: Photo{Path: p, Size: 1, MTime: 1, Fingerprint: full(byte('a' + i)), Version: SchemaVersion}})
	}
	st.Save(rs)
	for _, r := range rs { // /in first: the oldest failure
		st.RecordFixity(r.Photo.ID, r.Photo.Fingerprint, "changed")
		st.DB.Exec(`UPDATE fixity SET checked_at = checked_at + ? WHERE photo_id = ?`, r.Photo.ID, r.Photo.ID)
	}
	fs, err := st.FixityFailuresUnder("/in", 1)
	if err != nil || len(fs) != 1 || fs[0].Path != "/in/a.jpg" {
		t.Fatalf("%+v %v", fs, err)
	}
	if fs, _ := st.FixityFailuresUnder("", 2); len(fs) != 2 || fs[0].Path != "/out/c.jpg" {
		t.Fatalf("all: %+v", fs)
	}
}

// A photo tried and not checked (edited since it was indexed, say), then
// indexed again with its new content, is new content never checked: it
// goes first, its try (of the old content) no longer holding it back.
func TestFixityTriedThenIndexedAgain(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rs := []*Result{
		{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('1'), Version: SchemaVersion}},
		{Photo: Photo{Path: "/a/2.jpg", Size: 1, MTime: 1, Fingerprint: full('2'), Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	edited, checked := rs[0].Photo.ID, rs[1].Photo.ID
	st.RecordFixity(checked, full('2'), "")
	st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 100`)
	if err := st.TriedFixity(edited); err != nil {
		t.Fatal(err)
	}
	if q, _ := st.VerifyQueue("", 1<<40, ToVerify{}, 10); len(q) != 2 || q[0].ID != checked {
		t.Fatalf("tried, not first: %+v", q)
	}
	again := &Result{Photo: Photo{Path: "/a/1.jpg", Size: 2, MTime: 2, Fingerprint: full('3'), Version: SchemaVersion}}
	if err := st.Save([]*Result{again}); err != nil {
		t.Fatal(err)
	}
	if q, _ := st.VerifyQueue("", 1<<40, ToVerify{}, 10); len(q) != 2 || q[0].ID != edited || q[0].Key != 0 {
		t.Fatalf("new content held back by a try of the old: %+v", q)
	}
}
