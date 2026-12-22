package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	if q[0].ID != id(1) || q[1].ID != id(2) || q[2].ID != id(3) {
		t.Fatalf("the failed one and those never checked first: %+v", q)
	}
	// past a cursor
	if next, _ := st.VerifyQueue("", 1<<40, q[2], 10); len(next) != 1 || next[0].ID != id(0) {
		t.Fatalf("after the cursor: %+v", next)
	}
	if q, _ := st.VerifyQueue("/a", 1<<40, ToVerify{}, 10); len(q) != 3 {
		t.Fatalf("below /a: %+v", q)
	}
	// those checked since a run began are not listed to it again (the
	// failed one is, to a later run: it is passed by the cursor)
	if q, _ := st.VerifyQueue("", 1, ToVerify{}, 10); len(q) != 3 {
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

// A failure stays when the photo is indexed again with the content that was
// found in place of what was catalogued (forced, its date touched): the
// catalogue then holds the fingerprint of the corrupted file, which is not a
// check that passed. It stays for a photo with another row too (the file's
// folder renamed, its old name pruned). It is not for new content indexed
// (an edit), nor once a check finds the content first catalogued again.
func TestFixityFailureStaysWhenIndexedAgain(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "r.db"))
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
	id := rs[0].Photo.ID
	if err := st.RecordFixity(id, full('1'), full('r')); err != nil {
		t.Fatal(err)
	}
	failed := func(when string, id int64, path string) {
		t.Helper()
		if at, ok, err := st.FixityOf(id); err != nil || at == 0 || ok {
			t.Fatalf("%s: the photo reads %d %v %v, want a failure", when, at, ok, err)
		}
		if fs, err := st.FixityFailures(10); err != nil || len(fs) != 1 || fs[0].ID != id || fs[0].Path != path || fs[0].CheckedAt == 0 {
			t.Fatalf("%s: failures %+v %v", when, fs, err)
		}
		if s, err := st.FixityStatusOf(""); err != nil || s.Failed != 1 || s.Checked != 1 {
			t.Fatalf("%s: status %+v %v", when, s, err)
		}
	}
	failed("found", id, "/a/1.jpg")
	// indexed again, the corrupted content fingerprinted
	if err := st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('r'), Version: SchemaVersion}}}); err != nil {
		t.Fatal(err)
	}
	failed("indexed again", id, "/a/1.jpg")
	q, err := st.VerifyQueue("", 1<<40, ToVerify{}, 10)
	if err != nil || len(q) != 2 || q[0].ID != id || !q[0].Rot || q[1].Rot {
		t.Fatalf("queue: %+v %v", q, err)
	}
	if was, err := st.RotOf(full('r')); err != nil || len(was) != 1 || was[0] != full('1') {
		t.Fatalf("what the corrupted content replaced: %v %v", was, err)
	}
	// its folder renamed: the file is catalogued under its new name, and
	// the old name pruned
	moved := &Result{Photo: Photo{Path: "/b/1.jpg", Size: 1, MTime: 1, Fingerprint: full('r'), Version: SchemaVersion}}
	if err := st.Save([]*Result{moved}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`DELETE FROM photos WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	id = moved.Photo.ID
	failed("renamed", id, "/b/1.jpg")
	// a check that finds the content first catalogued (restored from a
	// backup) clears it, though the catalogue still holds the other
	if err := st.RecordFixity(id, full('1'), ""); err != nil {
		t.Fatal(err)
	}
	if at, ok, _ := st.FixityOf(id); at == 0 || !ok {
		t.Fatalf("restored: %d %v", at, ok)
	}
	if fs, _ := st.FixityFailures(10); len(fs) != 0 {
		t.Fatalf("restored: failures %+v", fs)
	}
	if q, _ := st.VerifyQueue("", 1<<40, ToVerify{}, 10); len(q) != 2 || q[0].ID == id {
		t.Fatalf("restored and checked, still first in the queue: %+v", q)
	}
	// and indexed again with its content, it is still checked
	st.Save([]*Result{{Photo: Photo{Path: "/b/1.jpg", Size: 1, MTime: 1, Fingerprint: full('1'), Version: SchemaVersion}}})
	if at, ok, _ := st.FixityOf(id); at == 0 || !ok {
		t.Fatalf("restored, indexed again: %d %v", at, ok)
	}
}

// The owner accepts a photo's content (edited on purpose with its date
// kept, and indexed again): it is no failure any more, also for another
// photo catalogued with that content, and stays none when a later check of
// another photo finds the same content in place of its own.
func TestAcceptFixity(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "a.db"))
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
	id := rs[0].Photo.ID
	st.RecordFixity(id, full('1'), full('e'))
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('e'), Version: SchemaVersion}}})
	if _, ok, _ := st.FixityOf(id); ok {
		t.Fatal("not a failure before it is accepted")
	}
	if err := st.AcceptFixity(id, full('e')); err != nil {
		t.Fatal(err)
	}
	if at, ok, _ := st.FixityOf(id); at == 0 || !ok {
		t.Fatalf("accepted: %d %v", at, ok)
	}
	if fs, _ := st.FixityFailures(10); len(fs) != 0 {
		t.Fatalf("accepted: failures %+v", fs)
	}
	// the same content found in place of another photo's
	st.RecordFixity(rs[1].Photo.ID, full('2'), full('e'))
	if at, ok, _ := st.FixityOf(id); at == 0 || !ok {
		t.Fatalf("accepted, then found elsewhere: %d %v", at, ok)
	}
	if q, _ := st.VerifyQueue("", 1<<40, ToVerify{}, 10); len(q) != 2 || q[0].Rot || q[1].Rot {
		t.Fatalf("queue: %+v", q)
	}
}

// Failures recorded before corrupted content was remembered apart from the
// photo's check (fixity_rot) are carried over when the catalogue is opened.
func TestFixityFailuresOfEarlierCatalogue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "o.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &Result{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('1'), Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	// as the earlier version recorded a failure, and its tables
	for _, q := range []string{`DROP TABLE IF EXISTS fixity_rot`,
		`INSERT INTO fixity (photo_id, fingerprint, checked_at, ok, got) VALUES (` + fmt.Sprint(r.Photo.ID) + `, '` + full('1') + `', 5, 0, '` + full('r') + `')`} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('r'), Version: SchemaVersion}}})
	if at, ok, err := st.FixityOf(r.Photo.ID); err != nil || at != 5 || ok {
		t.Fatalf("%d %v %v", at, ok, err)
	}
}

// A photo whose check failed is at the head of every run's queue, with
// those never checked (key 0): restored from a backup, it is cleared by the
// next run, not when its turn comes round again.
func TestFixityQueueFailedFirst(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var rs []*Result
	for i := range 4 {
		rs = append(rs, &Result{Photo: Photo{Path: fmt.Sprintf("/q/%d.jpg", i), Size: 1, MTime: 1, Fingerprint: full(byte('1' + i)), Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	id := func(i int) int64 { return rs[i].Photo.ID }
	// 0 and 1 checked long ago, 2 failed just now, 3 never checked
	st.RecordFixity(id(0), full('1'), "")
	st.RecordFixity(id(1), full('2'), "")
	st.DB.Exec(`UPDATE fixity SET checked_at = checked_at - 1000`)
	st.RecordFixity(id(2), full('3'), full('x'))
	q, err := st.VerifyQueue("", 1<<40, ToVerify{}, 10)
	if err != nil || len(q) != 4 || q[0].ID != id(2) || q[0].Key != 0 || q[1].ID != id(3) || q[2].ID != id(0) {
		t.Fatalf("%+v %v", q, err)
	}
	// a run that has passed it is not given it again
	if next, _ := st.VerifyQueue("", 1<<40, q[0], 10); len(next) != 3 || next[0].ID != id(3) {
		t.Fatalf("after it: %+v", next)
	}
	// checked and found good, it takes its turn
	st.RecordFixity(id(2), full('3'), "")
	if q, _ := st.VerifyQueue("", 1<<40, ToVerify{}, 10); len(q) != 4 || q[0].ID != id(3) || q[1].ID != id(0) || q[3].ID != id(2) {
		t.Fatalf("once good: %+v", q)
	}
}

// A catalogue made before a check recorded why a file could not be read
// gains the column when it is opened.
func TestFixityUnreadableInEarlierCatalogue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "e.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &Result{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('1'), Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	st.RecordFixity(r.Photo.ID, full('1'), "")
	if _, err := st.DB.Exec(`ALTER TABLE fixity DROP COLUMN error`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if x, err := st.Fixity(r.Photo.ID); err != nil || !x.OK || x.Error != "" {
		t.Fatalf("the check recorded before: %+v %v", x, err)
	}
	if err := st.RecordUnreadable(r.Photo.ID, full('1'), "input/output error"); err != nil {
		t.Fatal(err)
	}
	if x, err := st.Fixity(r.Photo.ID); err != nil || x.At == 0 || x.OK || x.Error != "input/output error" {
		t.Fatalf("%+v %v", x, err)
	}
	// its content found changed is not that kind
	st.RecordFixity(r.Photo.ID, full('1'), full('x'))
	if x, _ := st.Fixity(r.Photo.ID); x.OK || x.Error != "" {
		t.Fatalf("a content failure: %+v", x)
	}
	if s, _ := st.FixityStatusOf(""); s.Failed != 1 || s.Unread != 0 || s.Checked != 1 {
		t.Fatalf("status: %+v", s)
	}
}

// Opening a catalogue that has nothing to carry over writes nothing: it
// does not wait for another process that is writing (an index run saving
// its photos), nor fail when that takes long.
func TestOpenDoesNotWaitForAWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := &Result{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('1'), Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordFixity(r.Photo.ID, full('1'), full('r')); err != nil {
		t.Fatal(err)
	}
	tx, err := st.DB.Begin() // takes the write lock at once (_txlock=immediate)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE photos SET size = 2`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		other, err := Open(path)
		if err == nil {
			_, _, err = other.FixityOf(r.Photo.ID)
			other.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("opening the catalogue waits for the process writing to it")
	}
}

// Verify can run while an index does. What it found is recorded for a photo
// only while the catalogue still holds it as it was when listed for the
// check (its path, size, date and content): one indexed again meanwhile is
// neither checked nor tried by a look at what it was before. What was found
// in a file in place of its content is remembered all the same: the photo
// catalogued with that meanwhile is the corrupted one.
func TestFixityRecordedOnlyForThePhotoAsListed(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	save := func(path string, size, mtime int64, fp string) int64 {
		r := &Result{Photo: Photo{Path: path, Size: size, MTime: mtime, Fingerprint: fp, Version: SchemaVersion}}
		if err := st.Save([]*Result{r}); err != nil {
			t.Fatal(err)
		}
		return r.Photo.ID
	}
	listed := func(id int64) ToVerify {
		q, err := st.VerifyQueue("", 1<<40, ToVerify{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range q {
			if v.ID == id {
				return v
			}
		}
		t.Fatalf("photo %d is not in the queue: %+v", id, q)
		return ToVerify{}
	}
	id := save("/a/1.jpg", 1, 1, full('1'))
	other := save("/a/2.jpg", 1, 1, full('2'))
	v := listed(id)
	// as listed: recorded
	if still, err := st.RecordChecked(v, v.Fingerprint, ""); err != nil || !still {
		t.Fatalf("%v %v", still, err)
	}
	if at, ok, _ := st.FixityOf(id); at == 0 || !ok {
		t.Fatal("a check of the photo as listed was not recorded")
	}
	// indexed again with new content since it was listed
	st.DB.Exec(`DELETE FROM fixity`)
	save("/a/1.jpg", 2, 2, full('3'))
	if still, err := st.RecordChecked(v, v.Fingerprint, ""); err != nil || still {
		t.Fatalf("recorded for a photo indexed again meanwhile: %v %v", still, err)
	}
	if still, err := st.RecordUnreadableAs(v, "input/output error"); err != nil || still {
		t.Fatalf("a read error recorded for a photo indexed again meanwhile: %v %v", still, err)
	}
	if still, err := st.TriedFixityAs(v); err != nil || still {
		t.Fatalf("a try recorded for a photo indexed again meanwhile: %v %v", still, err)
	}
	var n int
	st.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM fixity) + (SELECT COUNT(*) FROM fixity_tries)`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows written for a photo indexed again meanwhile", n)
	}
	if q, _ := st.VerifyQueue("", 1<<40, ToVerify{}, 10); len(q) != 2 || q[0].ID != id || q[0].Key != 0 {
		t.Fatalf("its new content is not first in the queue, never checked: %+v", q)
	}
	// moved meanwhile (its path): not recorded either
	w := listed(other)
	if err := st.MovePath(other, "/b/2.jpg", 1); err != nil {
		t.Fatal(err)
	}
	if still, err := st.RecordChecked(w, w.Fingerprint, ""); err != nil || still {
		t.Fatalf("recorded for a photo moved meanwhile: %v %v", still, err)
	}
	// content found in place of what was listed, the photo indexed again
	// with exactly that meanwhile (index --force of the corrupted file):
	// no check of the row as listed, but the photo is a failure
	x := save("/a/x.jpg", 1, 1, full('7'))
	vx := listed(x)
	save("/a/x.jpg", 1, 1, full('8'))
	if still, err := st.RecordChecked(vx, full('7'), full('8')); err != nil || still {
		t.Fatalf("%v %v", still, err)
	}
	if at, ok, _ := st.FixityOf(x); at == 0 || ok {
		t.Fatalf("the corrupted content, indexed meanwhile, passes: at %d ok %v", at, ok)
	}
}

// Content found in a photo's file in place of its own marks that file, not
// the content: another photo properly catalogued with the same content (a
// file with another date) is no failure, and is not treated as one by
// verify. The corrupted file itself stays failed however it is catalogued
// again: forced, its date touched, or under a new name with its date.
func TestFixityRotIsOfTheFileNotOfAnyCopy(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rs := []*Result{
		{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('1'), Version: SchemaVersion}},
		// its own, proper content is what will be found in 1.jpg
		{Photo: Photo{Path: "/b/own.jpg", Size: 1, MTime: 200, Fingerprint: full('9'), Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	bad, own := rs[0].Photo.ID, rs[1].Photo.ID
	listed := func(id int64) ToVerify {
		t.Helper()
		q, err := st.VerifyQueue("", 1<<40, ToVerify{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range q {
			if v.ID == id {
				return v
			}
		}
		t.Fatalf("photo %d is not in the queue: %+v", id, q)
		return ToVerify{}
	}
	if still, err := st.RecordChecked(listed(bad), full('1'), full('9')); err != nil || !still {
		t.Fatalf("%v %v", still, err)
	}
	sound := func(when string) {
		t.Helper()
		if at, ok, err := st.FixityOf(own); err != nil || at != 0 || ok {
			t.Fatalf("%s: the other photo reads checked at %d, ok %v (%v): want never checked", when, at, ok, err)
		}
		if v := listed(own); v.Rot {
			t.Fatalf("%s: the other photo is listed as corrupted content indexed again", when)
		}
		fs, err := st.FixityFailures(10)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fs {
			if f.ID == own {
				t.Fatalf("%s: the other photo is among the failures: %+v", when, fs)
			}
		}
		if was, err := st.RotOfListed(listed(own)); err != nil || len(was) != 0 {
			t.Fatalf("%s: what the other photo's content replaced: %v %v", when, was, err)
		}
	}
	failed := func(when string, id int64) {
		t.Helper()
		if at, ok, err := st.FixityOf(id); err != nil || at == 0 || ok {
			t.Fatalf("%s: the corrupted photo reads %d %v %v, want a failure", when, at, ok, err)
		}
		// once it is catalogued with what was found in it
		if v := listed(id); v.Fingerprint == full('9') {
			if was, err := st.RotOfListed(v); err != nil || len(was) != 1 || was[0] != full('1') {
				t.Fatalf("%s: what its content replaced: %v %v", when, was, err)
			}
		}
		if s, err := st.FixityStatusOf(""); err != nil || s.Failed != 1 {
			t.Fatalf("%s: status %+v %v", when, s, err)
		}
	}
	sound("found")
	failed("found", bad)
	// forced: catalogued with what it holds, its date as it was
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('9'), Version: SchemaVersion}}})
	sound("indexed again")
	failed("indexed again", bad)
	if v := listed(bad); !v.Rot {
		t.Fatal("indexed again, it is not listed as corrupted content")
	}
	// its date touched
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 150, Fingerprint: full('9'), Version: SchemaVersion}}})
	sound("touched")
	failed("touched", bad)
	if v := listed(bad); !v.Rot {
		t.Fatal("touched, it is not listed as corrupted content: a check would pass it")
	}
	// under a new name (its folder renamed, the old name pruned), its date kept
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('9'), Version: SchemaVersion}}})
	moved := &Result{Photo: Photo{Path: "/c/1.jpg", Size: 1, MTime: 100, Fingerprint: full('9'), Version: SchemaVersion}}
	st.Save([]*Result{moved})
	st.DB.Exec(`DELETE FROM photos WHERE id = ?`, bad)
	sound("renamed")
	failed("renamed", moved.Photo.ID)
	// the other photo, checked, passes
	if still, err := st.RecordChecked(listed(own), full('9'), ""); err != nil || !still {
		t.Fatalf("%v %v", still, err)
	}
	if at, ok, _ := st.FixityOf(own); at == 0 || !ok {
		t.Fatalf("the other photo, checked: %d %v", at, ok)
	}
	failed("the other checked", moved.Photo.ID)
}

// Accepting a photo's content is for the photo as it is catalogued: if the
// index catalogued it again meanwhile (other content), nothing is accepted,
// nothing is forgotten, and the caller is told.
func TestAcceptFixityRefusesAPhotoIndexedMeanwhile(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := &Result{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('1'), Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	id := r.Photo.ID
	st.RecordFixity(id, full('1'), full('e'))
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('e'), Version: SchemaVersion}}})
	// read and found to be 'e'; the index then catalogues it with 'f'
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 2, MTime: 2, Fingerprint: full('f'), Version: SchemaVersion}}})
	if err := st.AcceptFixity(id, full('e')); !errors.Is(err, ErrNotAsAccepted) {
		t.Fatalf("accepting content the photo is no longer catalogued with: %v", err)
	}
	if was, _ := st.RotOf(full('e')); len(was) != 1 {
		t.Fatalf("what was found in place of the photo's content was forgotten: %v", was)
	}
	// catalogued with it again, it is still a failure, and can be accepted
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 1, Fingerprint: full('e'), Version: SchemaVersion}}})
	if at, ok, _ := st.FixityOf(id); at == 0 || ok {
		t.Fatalf("still a failure: %d %v", at, ok)
	}
	if err := st.AcceptFixity(id, full('e')); err != nil {
		t.Fatal(err)
	}
	if at, ok, _ := st.FixityOf(id); at == 0 || !ok {
		t.Fatalf("accepted: %d %v", at, ok)
	}
}

// A catalogue whose fixity_rot was made before it kept the file's date is
// carried over when opened: what it held applies as before (to any photo
// catalogued with that content), and new findings keep the date.
func TestOpenUpgradesFixityRot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &Result{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 7, Fingerprint: full('r'), Version: SchemaVersion}}
	if err := st.Save([]*Result{r}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE fixity_rot`,
		`CREATE TABLE fixity_rot (got TEXT NOT NULL, fingerprint TEXT NOT NULL, found_at INTEGER NOT NULL, PRIMARY KEY (got, fingerprint)) WITHOUT ROWID`,
		`INSERT INTO fixity_rot (got, fingerprint, found_at) VALUES ('` + full('r') + `', '` + full('1') + `', 5)`} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if at, ok, err := st.FixityOf(r.Photo.ID); err != nil || at != 5 || ok {
		t.Fatalf("carried over: at %d ok %v %v", at, ok, err)
	}
	var mtime int64 = -1
	if err := st.DB.QueryRow(`SELECT mtime FROM fixity_rot WHERE got = ?`, full('r')).Scan(&mtime); err != nil || mtime != 0 {
		t.Fatalf("the carried row's date: %d %v", mtime, err)
	}
	// two files found with the same content in place of the same: both kept
	for _, m := range []int64{11, 12} {
		p := &Result{Photo: Photo{Path: fmt.Sprintf("/b/%d.jpg", m), Size: 1, MTime: m, Fingerprint: full('2'), Version: SchemaVersion}}
		st.Save([]*Result{p})
		if err := st.RecordFixity(p.Photo.ID, full('2'), full('x')); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM fixity_rot WHERE got = ?`, full('x')).Scan(&n)
	if n != 2 {
		var def string
		st.DB.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'fixity_rot'`).Scan(&def)
		t.Fatalf("%d rows for two files, want 2; the table: %s", n, def)
	}
}

// The marker is of the file by its name too: another photo properly
// catalogued with the content found, in a file with the same date as the
// corrupted one's, is not a failure, before or after the corrupted file is
// indexed again, or its folder renamed.
func TestFixityRotIsOfTheNamedFile(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rs := []*Result{
		{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('1'), Version: SchemaVersion}},
		{Photo: Photo{Path: "/b/own.jpg", Size: 1, MTime: 100, Fingerprint: full('9'), Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	bad, own := rs[0].Photo.ID, rs[1].Photo.ID
	listed := func(id int64) ToVerify {
		t.Helper()
		q, err := st.VerifyQueue("", 1<<40, ToVerify{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range q {
			if v.ID == id {
				return v
			}
		}
		t.Fatalf("photo %d is not in the queue: %+v", id, q)
		return ToVerify{}
	}
	if still, err := st.RecordChecked(listed(bad), full('1'), full('9')); err != nil || !still {
		t.Fatalf("%v %v", still, err)
	}
	sound := func(when string) {
		t.Helper()
		if at, ok, err := st.FixityOf(own); err != nil || at != 0 || ok {
			t.Fatalf("%s: the other photo, with the same date, reads checked at %d, ok %v (%v): want never checked", when, at, ok, err)
		}
		if v := listed(own); v.Rot {
			t.Fatalf("%s: the other photo is listed as corrupted content indexed again", when)
		}
		if fs, _ := st.FixityFailures(10); len(fs) != 1 || fs[0].ID == own {
			t.Fatalf("%s: failures: %+v", when, fs)
		}
		if was, err := st.RotOfListed(listed(own)); err != nil || len(was) != 0 {
			t.Fatalf("%s: what the other photo's content replaced: %v %v", when, was, err)
		}
	}
	failed := func(when string, id int64) {
		t.Helper()
		if at, ok, err := st.FixityOf(id); err != nil || at == 0 || ok {
			t.Fatalf("%s: the corrupted photo reads %d %v %v, want a failure", when, at, ok, err)
		}
	}
	sound("found")
	failed("found", bad)
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('9'), Version: SchemaVersion}}})
	sound("indexed again")
	failed("indexed again", bad)
	if v := listed(bad); !v.Rot {
		t.Fatal("indexed again, it is not listed as corrupted content")
	}
	// while the corrupted file's record is there, the marker is of that
	// record alone: not of a photo of the same name, date and content
	twin := &Result{Photo: Photo{Path: "/d/1.jpg", Size: 1, MTime: 100, Fingerprint: full('9'), Version: SchemaVersion}}
	st.Save([]*Result{twin})
	if at, ok, err := st.FixityOf(twin.Photo.ID); err != nil || at != 0 || ok {
		t.Fatalf("a photo of the same name, date and content reads checked at %d, ok %v (%v): want never checked", at, ok, err)
	}
	if v := listed(twin.Photo.ID); v.Rot {
		t.Fatal("a photo of the same name, date and content is listed as corrupted content")
	}
	st.DB.Exec(`DELETE FROM photos WHERE id = ?`, twin.Photo.ID)
	// found with other content still: that too is in place of the first,
	// in this file
	if err := st.RotAgain(listed(bad), full('z')); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := st.DB.QueryRow(`SELECT name FROM fixity_rot WHERE got = ? AND fingerprint = ? AND mtime = 100`, full('z'), full('1')).Scan(&name); err != nil || name != "1.jpg" {
		t.Fatalf("found again with other content: marked for %q (%v), want 1.jpg", name, err)
	}
	// its folder renamed (the old name pruned), its name and date kept
	moved := &Result{Photo: Photo{Path: "/c/1.jpg", Size: 1, MTime: 100, Fingerprint: full('9'), Version: SchemaVersion}}
	st.Save([]*Result{moved})
	st.DB.Exec(`DELETE FROM photos WHERE id = ?`, bad)
	sound("renamed")
	failed("renamed", moved.Photo.ID)
}

// Accepting one file's content leaves the marker of another file found
// with the same content in place of the same: that one is still a failure.
func TestAcceptFixityLeavesOtherFilesMarkers(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rs := []*Result{
		{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('a'), Version: SchemaVersion}},
		{Photo: Photo{Path: "/b/2.jpg", Size: 1, MTime: 200, Fingerprint: full('a'), Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	one, two := rs[0].Photo.ID, rs[1].Photo.ID
	for _, id := range []int64{one, two} {
		if err := st.RecordFixity(id, full('a'), full('x')); err != nil {
			t.Fatal(err)
		}
	}
	// both indexed again as they are (forced)
	st.Save([]*Result{
		{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('x'), Version: SchemaVersion}},
		{Photo: Photo{Path: "/b/2.jpg", Size: 1, MTime: 200, Fingerprint: full('x'), Version: SchemaVersion}},
	})
	if s, err := st.FixityStatusOf(""); err != nil || s.Failed != 2 {
		t.Fatalf("before: %+v %v", s, err)
	}
	if err := st.AcceptFixity(one, full('x')); err != nil {
		t.Fatal(err)
	}
	if at, ok, err := st.FixityOf(one); err != nil || at == 0 || !ok {
		t.Fatalf("the accepted one: %d %v %v", at, ok, err)
	}
	if at, ok, err := st.FixityOf(two); err != nil || at == 0 || ok {
		t.Fatalf("the other file, not accepted, reads checked at %d, ok %v (%v): want still a failure", at, ok, err)
	}
	if s, err := st.FixityStatusOf(""); err != nil || s.Failed != 1 {
		t.Fatalf("after: %+v %v", s, err)
	}
	// the accepted one's date touched since it was found, then accepted:
	// its own marker goes, with the date it was found with
	st.Save([]*Result{{Photo: Photo{Path: "/b/2.jpg", Size: 1, MTime: 250, Fingerprint: full('x'), Version: SchemaVersion}}})
	if at, ok, _ := st.FixityOf(two); at == 0 || ok {
		t.Fatalf("touched: %d %v", at, ok)
	}
	if err := st.AcceptFixity(two, full('x')); err != nil {
		t.Fatal(err)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM fixity_rot`).Scan(&n)
	if at, ok, _ := st.FixityOf(two); at == 0 || !ok || n != 0 {
		t.Fatalf("both accepted: the second reads %d %v, %d markers left", at, ok, n)
	}
}

// A fixity_rot made when its key was the fingerprints and the date is made
// anew with the file's name: its rows are kept, for any name.
func TestOpenUpgradesDatedFixityRot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &Result{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 7, Fingerprint: full('r'), Version: SchemaVersion}}
	other := &Result{Photo: Photo{Path: "/a/2.jpg", Size: 1, MTime: 8, Fingerprint: full('r'), Version: SchemaVersion}}
	if err := st.Save([]*Result{r, other}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE fixity_rot`,
		`CREATE TABLE fixity_rot (got TEXT NOT NULL, fingerprint TEXT NOT NULL, found_at INTEGER NOT NULL, mtime INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (got, fingerprint, mtime)) WITHOUT ROWID`,
		`INSERT INTO fixity_rot (got, fingerprint, found_at, mtime) VALUES ('` + full('r') + `', '` + full('1') + `', 5, 7)`} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if at, ok, err := st.FixityOf(r.Photo.ID); err != nil || at != 5 || ok {
		t.Fatalf("carried over: at %d ok %v %v", at, ok, err)
	}
	if at, ok, err := st.FixityOf(other.Photo.ID); err != nil || at != 0 || ok {
		t.Fatalf("a file with another date: at %d ok %v %v, want never checked", at, ok, err)
	}
	var mtime int64
	name := "?"
	if err := st.DB.QueryRow(`SELECT mtime, name FROM fixity_rot WHERE got = ?`, full('r')).Scan(&mtime, &name); err != nil || mtime != 7 || name != "" {
		t.Fatalf("the carried row: date %d name %q %v", mtime, name, err)
	}
	// two files with one date found with the same content in place of the
	// same: both kept
	for _, n := range []string{"/b/x.jpg", "/b/y.jpg"} {
		p := &Result{Photo: Photo{Path: n, Size: 1, MTime: 11, Fingerprint: full('2'), Version: SchemaVersion}}
		st.Save([]*Result{p})
		if err := st.RecordFixity(p.Photo.ID, full('2'), full('x')); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM fixity_rot WHERE got = ?`, full('x')).Scan(&n)
	if n != 2 {
		var def string
		st.DB.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'fixity_rot'`).Scan(&def)
		t.Fatalf("%d rows for two files with one date, want 2; the table: %s", n, def)
	}
}

// A marker says nothing of another photo once checked with the same
// content: that one, edited into the content found in the corrupted file
// and indexed again, has not been checked with what it holds now.
func TestFixityMarkerIsNoCheckOfAnotherPhoto(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rs := []*Result{
		{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('a'), Version: SchemaVersion}},
		{Photo: Photo{Path: "/b/2.jpg", Size: 1, MTime: 200, Fingerprint: full('a'), Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	bad, edited := rs[0].Photo.ID, rs[1].Photo.ID
	// both checked; the first found holding other content
	if err := st.RecordFixity(edited, full('a'), ""); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordFixity(bad, full('a'), full('b')); err != nil {
		t.Fatal(err)
	}
	// the second edited into that very content, and indexed again
	st.Save([]*Result{{Photo: Photo{Path: "/b/2.jpg", Size: 1, MTime: 300, Fingerprint: full('b'), Version: SchemaVersion}}})
	if at, ok, err := st.FixityOf(edited); err != nil || at != 0 || ok {
		t.Fatalf("the edited photo reads checked at %d, ok %v (%v): want never checked with what it holds", at, ok, err)
	}
	if s, err := st.FixityStatusOf(""); err != nil || s.Failed != 1 {
		t.Fatalf("status: %+v %v", s, err)
	}
	q, err := st.VerifyQueue("", 1<<40, ToVerify{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range q {
		if v.ID == edited && (v.Key != 0 || v.Rot) {
			t.Fatalf("the edited photo is queued as checked or as corrupted content: %+v", v)
		}
	}
	// the corrupted one, indexed again as it is, is still a failure
	st.Save([]*Result{{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('b'), Version: SchemaVersion}}})
	if at, ok, err := st.FixityOf(bad); err != nil || at == 0 || ok {
		t.Fatalf("the corrupted photo: %d %v %v", at, ok, err)
	}
	if at, ok, err := st.FixityOf(edited); err != nil || at != 0 || ok {
		t.Fatalf("then the edited photo reads checked at %d, ok %v (%v)", at, ok, err)
	}
}

// An earlier failure is carried over for its own photo: another photo's
// marker for the same two contents does not stand in for it. A photo
// failed before markers were kept, and indexed again as it is, is a
// failure once the catalogue is opened, whatever other markers there are.
func TestOpenCarriesEachPhotosFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rs := []*Result{
		{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('a'), Version: SchemaVersion}},
		{Photo: Photo{Path: "/b/2.jpg", Size: 1, MTime: 200, Fingerprint: full('a'), Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	one, two := rs[0].Photo.ID, rs[1].Photo.ID
	for _, id := range []int64{one, two} {
		if err := st.RecordFixity(id, full('a'), full('x')); err != nil {
			t.Fatal(err)
		}
	}
	// the second's failure as an earlier catalogue held it: its check
	// alone, no marker
	if _, err := st.DB.Exec(`DELETE FROM fixity_rot WHERE photo_id = ?`, two); err != nil {
		t.Fatal(err)
	}
	st.Save([]*Result{{Photo: Photo{Path: "/b/2.jpg", Size: 1, MTime: 200, Fingerprint: full('x'), Version: SchemaVersion}}})
	st.Close()
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if at, ok, err := st.FixityOf(two); err != nil || at == 0 || ok {
		t.Fatalf("the photo failed earlier, indexed again as it is, reads checked at %d, ok %v (%v): want a failure", at, ok, err)
	}
	if at, ok, err := st.FixityOf(one); err != nil || at == 0 || ok {
		t.Fatalf("the other: %d %v %v", at, ok, err)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM fixity_rot`).Scan(&n)
	if n != 2 {
		t.Fatalf("%d markers, want one for each photo", n)
	}
}

// Accepting one photo whose failure is known only by a marker from before
// files were kept (it stands for any file) leaves the other photos failed
// the same way failed: each keeps a marker of its own.
func TestAcceptFixityKeepsOthersOfAnEarlierMarker(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "i.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rs := []*Result{
		{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('a'), Version: SchemaVersion}},
		{Photo: Photo{Path: "/b/2.jpg", Size: 1, MTime: 200, Fingerprint: full('a'), Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	one, two := rs[0].Photo.ID, rs[1].Photo.ID
	for _, id := range []int64{one, two} {
		if err := st.RecordFixity(id, full('a'), full('x')); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{`DELETE FROM fixity_rot`,
		`INSERT INTO fixity_rot (got, fingerprint, found_at) VALUES ('` + full('x') + `', '` + full('a') + `', 5)`} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st.Save([]*Result{
		{Photo: Photo{Path: "/a/1.jpg", Size: 1, MTime: 100, Fingerprint: full('x'), Version: SchemaVersion}},
		{Photo: Photo{Path: "/b/2.jpg", Size: 1, MTime: 200, Fingerprint: full('x'), Version: SchemaVersion}},
	})
	if s, err := st.FixityStatusOf(""); err != nil || s.Failed != 2 {
		t.Fatalf("before: %+v %v", s, err)
	}
	if err := st.AcceptFixity(one, full('x')); err != nil {
		t.Fatal(err)
	}
	if at, ok, err := st.FixityOf(one); err != nil || at == 0 || !ok {
		t.Fatalf("the accepted one: %d %v %v", at, ok, err)
	}
	if at, ok, err := st.FixityOf(two); err != nil || at == 0 || ok {
		t.Fatalf("the other, not accepted, reads checked at %d, ok %v (%v): want still a failure", at, ok, err)
	}
}

// Content found in a file otherwise than by a check (a relocated
// collection's file that is not the photo relocated there) marks that
// file, which has no record yet, by its name and date: the photo it is
// catalogued as is a failure until accepted, and another photo properly
// catalogued with the same content is not. Nothing is noted of a
// fingerprint that is not of whole content.
func TestNoteRot(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "n.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.NoteRot(full('2'), full('1'), "/new/a.jpg", 7); err != nil {
		t.Fatal(err)
	}
	for _, none := range [][2]string{{full('2')[:24], full('1')}, {full('3'), ""}, {full('4'), full('4')}} {
		if err := st.NoteRot(none[0], none[1], "/new/a.jpg", 7); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var name string
	if err := st.DB.QueryRow(`SELECT COUNT(*), MAX(name) FROM fixity_rot WHERE photo_id = 0 AND mtime = 7`).Scan(&n, &name); err != nil || n != 1 || name != "a.jpg" {
		t.Fatalf("%d markers, of %q (%v): want one, of a.jpg", n, name, err)
	}
	rs := []*Result{
		{Photo: Photo{Path: "/new/a.jpg", Size: 1, MTime: 7, Fingerprint: full('2'), Version: SchemaVersion}},
		{Photo: Photo{Path: "/new/own.jpg", Size: 1, MTime: 7, Fingerprint: full('2'), Version: SchemaVersion}},
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	if fs, err := st.FixityFailures(10); err != nil || len(fs) != 1 || fs[0].ID != rs[0].Photo.ID {
		t.Fatalf("failures: %+v %v, want the file the content was found in alone", fs, err)
	}
	if was, err := st.RotOf(full('2')); err != nil || len(was) != 1 || was[0] != full('1') {
		t.Fatalf("found in place of %v %v", was, err)
	}
	if err := st.AcceptFixity(rs[0].Photo.ID, full('2')); err != nil {
		t.Fatal(err)
	}
	if fs, err := st.FixityFailures(10); err != nil || len(fs) != 0 {
		t.Fatalf("after accepting it: %+v %v", fs, err)
	}
}
