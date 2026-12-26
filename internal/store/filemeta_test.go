package store

import (
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"testing"
)

func metaStore(t *testing.T, n int) (*Store, []*Result) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var rs []*Result
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("/m/%d.jpg", i)
		rs = append(rs, &Result{Photo: Photo{Path: p, Size: 1, MTime: 1, Fingerprint: p, Overall: float64(i), Version: SchemaVersion}})
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	return st, rs
}

func intp(v int) *int { return &v }

// What a file says is saved with the photo, read back as it was, kept
// when a re-index could not read it, replaced when read again, and goes
// with the photo.
func TestFileMetaRoundTrip(t *testing.T) {
	st, rs := metaStore(t, 2)
	want := &FileMeta{Title: "Moon walk", Caption: "Buzz Aldrin", Headline: "Apollo 11", Keywords: []string{"space", "NASA", " "},
		Rating: intp(0), Label: "Red", Creator: "Neil Armstrong", Place: "Tranquility Base, Moon",
		People:  []FileRegion{{Name: "Buzz Aldrin", X: 0.25, Y: 0.1, W: 0.5, H: 0.8}, {Name: "Neil Armstrong"}},
		Sources: []string{"embedded XMP", "a.xmp"}, Sidecar: "/m/0.xmp", SidecarSize: 123, SidecarMTime: 456, ReadAt: 789}
	rs[0].Meta = want
	if err := st.Save(rs[:1]); err != nil {
		t.Fatal(err)
	}
	got, err := st.FileMetaOf(rs[0].Photo.ID)
	want.Keywords = []string{"space", "NASA"} // a blank one is no keyword
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("read back\n got %+v\nwant %+v (%v)", got, want, err)
	}
	if got.Rating == nil || *got.Rating != 0 {
		t.Fatal("a 0 rating read back as none")
	}
	k, _ := st.Lookup("/m/0.jpg")
	if !k.MetaRead || k.Sidecar != "/m/0.xmp" || k.SidecarSize != 123 || k.SidecarMTime != 456 {
		t.Fatalf("lookup: %+v", k)
	}
	if m, err := st.FileMetaOf(rs[1].Photo.ID); m != nil || err != nil {
		t.Fatalf("never read: %+v %v", m, err)
	}
	if k, _ := st.Lookup("/m/1.jpg"); k.MetaRead || k.Sidecar != "" {
		t.Fatalf("never read, lookup: %+v", k)
	}
	kw := func(id int64) []string {
		rows, err := st.DB.Query(`SELECT keyword FROM photo_keywords WHERE photo_id = ? ORDER BY keyword`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var k string
			rows.Scan(&k)
			out = append(out, k)
		}
		return out
	}
	if got := kw(rs[0].Photo.ID); !reflect.DeepEqual(got, []string{"NASA", "space"}) {
		t.Fatalf("keywords %q", got)
	}

	// re-indexed without reading the file: what was read stays
	rs[0].Meta = nil
	rs[0].Photo.Overall = 9
	if err := st.Save(rs[:1]); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.FileMetaOf(rs[0].Photo.ID); got == nil || got.Title != "Moon walk" {
		t.Fatalf("kept: %+v", got)
	}
	// read again: replaced, keywords and all (case aside, one keyword)
	if err := st.SetFileMeta(rs[0].Photo.ID, &FileMeta{Keywords: []string{"Moon", "moon"}}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.FileMetaOf(rs[0].Photo.ID)
	if got.Title != "" || got.Rating != nil || got.People != nil || got.Sidecar != "" || got.ReadAt == 0 {
		t.Fatalf("replaced: %+v", got)
	}
	if got := kw(rs[0].Photo.ID); len(got) != 1 || got[0] != "Moon" {
		t.Fatalf("keywords %q", got)
	}
	// a photo gone meanwhile: nothing recorded, no error
	if err := st.SetFileMeta(99999, &FileMeta{Title: "x"}); err != nil {
		t.Fatal(err)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM photo_meta WHERE photo_id = 99999`).Scan(&n)
	if n != 0 {
		t.Fatal("metadata recorded for a missing photo")
	}
	// the photo goes: so does what its file said
	if _, err := st.DB.Exec(`DELETE FROM photos WHERE id = ?`, rs[0].Photo.ID); err != nil {
		t.Fatal(err)
	}
	st.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM photo_meta) + (SELECT COUNT(*) FROM photo_keywords)`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left behind", n)
	}
}

func TestFileMetaEmpty(t *testing.T) {
	var none *FileMeta
	if !none.Empty() || !(&FileMeta{Sources: []string{"IPTC"}, Sidecar: "x.xmp", ReadAt: 1}).Empty() {
		t.Fatal("says nothing")
	}
	for _, m := range []FileMeta{{Title: "t"}, {Caption: "c"}, {Headline: "h"}, {Keywords: []string{"k"}}, {Rating: intp(0)},
		{Label: "l"}, {Creator: "c"}, {Place: "p"}, {People: []FileRegion{{Name: "n"}}}} {
		if m.Empty() {
			t.Errorf("%+v said nothing", m)
		}
	}
}

// Keyword is one whole keyword in any case; each of Words is found in the
// title, headline, caption, keywords or place, literally (% and _ too).
func TestKeywordAndWordsFilters(t *testing.T) {
	st, rs := metaStore(t, 7)
	metas := []*FileMeta{
		{Title: "March in Paris", Keywords: []string{"Paris", "protest"}},
		{Caption: "A Parisian café", Keywords: []string{"Parisian"}},
		{Headline: "Protest", Place: "Lyon, France", Keywords: []string{"paris"}},
		{Caption: "100% cotton", Keywords: []string{"fabric"}},
		{Caption: "1000 threads, a_b"},
		{Title: "Ein STRASSENFEST", Keywords: []string{"Été", "straße"}},
	}
	for i, m := range metas {
		if m != nil {
			if err := st.SetFileMeta(rs[i].Photo.ID, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	match := func(f Filter) []int {
		t.Helper()
		f.Limit = 100
		f.Sort = "path"
		ps, _, err := st.Browse(f)
		if err != nil {
			t.Fatal(err)
		}
		var out []int
		for _, p := range ps {
			for i, r := range rs {
				if r.Photo.ID == p.ID {
					out = append(out, i)
				}
			}
		}
		if n, err := st.FilterCount(f); err != nil || n != len(out) {
			t.Fatalf("%+v: count %d, listed %d (%v)", f, n, len(out), err)
		}
		return out
	}
	for _, c := range []struct {
		f    Filter
		want []int
	}{
		{Filter{Keyword: "PARIS"}, []int{0, 2}},
		{Filter{Keyword: " paris "}, []int{0, 2}},
		{Filter{Keyword: "Pari"}, nil},
		{Filter{Words: "paris"}, []int{0, 1, 2}},
		{Filter{Words: "protest france"}, []int{2}},
		{Filter{Words: "march"}, []int{0}},
		{Filter{Words: "lyon"}, []int{2}},
		{Filter{Words: "café"}, []int{1}},
		{Filter{Words: "100%"}, []int{3}},
		{Filter{Words: "a_b"}, []int{4}},
		{Filter{Words: "a%b"}, nil},
		{Filter{Words: `\`}, nil},
		{Filter{Keyword: "paris", Words: "lyon"}, []int{2}},
		{Filter{Words: "  "}, []int{0, 1, 2, 3, 4, 5, 6}},
		// in any case, as Unicode has it (not ASCII alone)
		{Filter{Keyword: "ÉTÉ"}, []int{5}},
		{Filter{Keyword: "STRASSE"}, []int{5}},
		{Filter{Words: "CAFÉ"}, []int{1}},
		{Filter{Words: "straßenfest été"}, []int{5}},
	} {
		if got := match(c.f); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: got %v, want %v", c.f, got, c.want)
		}
	}
	if !(Filter{Keyword: "x"}).Narrows() || !(Filter{Words: "x"}).Narrows() || (Filter{Words: " "}).Narrows() {
		t.Fatal("Narrows")
	}
	if !(Filter{Keyword: "x"}).photoFirst() || !(Filter{Words: "x"}).photoFirst() || (Filter{Keyword: " "}).photoFirst() {
		t.Fatal("photoFirst: a keyword's photos are found through its index, then grouped")
	}
}

func TestKeywordCountsAndMetaUnread(t *testing.T) {
	st, rs := metaStore(t, 5)
	for i, kws := range [][]string{{"b", "a"}, {"B"}, {"b", "c"}, nil} {
		if err := st.SetFileMeta(rs[i].Photo.ID, &FileMeta{Keywords: kws}); err != nil {
			t.Fatal(err)
		}
	}
	ks, err := st.KeywordCounts(10)
	if err != nil || len(ks) != 3 || ks[0].Photos != 3 || ks[0].Keyword == "" || ks[1] != (KeywordCount{"a", 1}) || ks[2] != (KeywordCount{"c", 1}) {
		t.Fatalf("%+v %v", ks, err)
	}
	if ks, _ := st.KeywordCounts(1); len(ks) != 1 {
		t.Fatalf("limit: %+v", ks)
	}
	left, err := st.MetaUnread(0, 10)
	if err != nil || len(left) != 1 || left[0] != (MetaToRead{rs[4].Photo.ID, "/m/4.jpg", rs[4].Photo.Size, rs[4].Photo.MTime}) {
		t.Fatalf("unread: %+v %v", left, err)
	}
	if left, _ := st.MetaUnread(rs[4].Photo.ID, 10); len(left) != 0 {
		t.Fatalf("after the last: %+v", left)
	}
	st.DB.Exec(`DELETE FROM photo_meta`)
	if left, _ := st.MetaUnread(rs[1].Photo.ID, 2); len(left) != 2 || left[0].ID != rs[2].Photo.ID || left[1].ID != rs[3].Photo.ID {
		t.Fatalf("after %d, 2: %+v", rs[1].Photo.ID, left)
	}
}

// Keywords differing only in case, as Unicode has it, are one keyword.
func TestKeywordCountsUnicode(t *testing.T) {
	st, rs := metaStore(t, 3)
	for i, kws := range [][]string{{"Été"}, {"été"}, {"ÉTÉ", "été"}} {
		if err := st.SetFileMeta(rs[i].Photo.ID, &FileMeta{Keywords: kws}); err != nil {
			t.Fatal(err)
		}
	}
	ks, err := st.KeywordCounts(10)
	if err != nil || len(ks) != 1 || ks[0].Photos != 3 {
		t.Fatalf("%+v %v", ks, err)
	}
}

// A region that is not finite, however it came, does not stop the photo
// being recorded.
func TestFileMetaNotFinite(t *testing.T) {
	st, rs := metaStore(t, 1)
	rs[0].Meta = &FileMeta{Title: "t", People: []FileRegion{{Name: "Ada", X: math.NaN(), Y: 0.1, W: math.Inf(1), H: 0.2}}}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	m, err := st.FileMetaOf(rs[0].Photo.ID)
	if err != nil || m == nil || m.People[0] != (FileRegion{Name: "Ada"}) {
		t.Fatalf("%+v %v", m, err)
	}
}

// Keywords that differ only in case, as Unicode has it (or in how an accent
// is written), are one: shown once, as first spelt.
func TestFileMetaKeywordsOnceInAnyCase(t *testing.T) {
	st, rs := metaStore(t, 1)
	kws := []string{"Straße", "STRASSE", "Été", "e\u0301te\u0301", "beach"}
	if err := st.SetFileMeta(rs[0].Photo.ID, &FileMeta{Keywords: kws}); err != nil {
		t.Fatal(err)
	}
	m, err := st.FileMetaOf(rs[0].Photo.ID)
	if err != nil || m == nil || !reflect.DeepEqual(m.Keywords, []string{"Straße", "Été", "beach"}) {
		t.Fatalf("%+v %v", m, err)
	}
}

// A keyword with a line break in it (a file can hold one) is one keyword,
// the break a space: read back as one, counted as one, and found by the
// Keyword filter. Keywords are kept a line each.
func TestFileMetaKeywordWithLineBreak(t *testing.T) {
	st, rs := metaStore(t, 2)
	id := rs[0].Photo.ID
	if err := st.SetFileMeta(id, &FileMeta{Keywords: []string{"red\nfox", "grey \r\n wolf", "red fox", "owl", "\n"}}); err != nil {
		t.Fatal(err)
	}
	m, err := st.FileMetaOf(id)
	if err != nil || m == nil || !reflect.DeepEqual(m.Keywords, []string{"red fox", "grey wolf", "owl"}) {
		t.Fatalf("%q %v", m.Keywords, err)
	}
	ks, err := st.KeywordCounts(10)
	if err != nil || !reflect.DeepEqual(ks, []KeywordCount{{"grey wolf", 1}, {"owl", 1}, {"red fox", 1}}) {
		t.Fatalf("%+v %v", ks, err)
	}
	for _, k := range m.Keywords { // as a photo's page links them
		ps, _, err := st.Browse(Filter{Keyword: k, Limit: 10})
		if err != nil || len(ps) != 1 || ps[0].ID != id {
			t.Errorf("keyword %q finds %d photos (%v)", k, len(ps), err)
		}
	}
}
