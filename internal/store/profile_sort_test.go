package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

// sortFixture is a catalogue whose photos the profile photojournalism
// scores in another order than the general taste does; /a/sub/3.jpg has
// no profile score (as a photo without a CLIP embedding).
func sortFixture(t *testing.T) (*Store, map[string]int64) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	mustProfile(t, st, "Photojournalism")
	var rs []*Result
	for i, x := range []struct {
		path             string
		overall, general float64
		profile          float64 // < 0: none
		mono             bool
	}{
		{"/a/1.jpg", 10, 9, 2, true}, {"/a/2.jpg", 80, 8, 6, false}, {"/a/sub/3.jpg", 60, 7, -1, true},
		{"/b/4.jpg", 90, 3, 9, false}, {"/c/5.jpg", 70, 2, 7, true}, {"/c2/6.jpg", 95, 1, 4, true},
	} {
		r := &Result{Photo: Photo{Path: x.path, Size: 1, MTime: 1, Fingerprint: fmt.Sprint(i), Overall: x.overall,
			Aesthetic: sql.NullFloat64{Float64: x.general, Valid: true}, Monochrome: x.mono, Version: SchemaVersion}}
		if x.profile >= 0 {
			r.ProfileScores = map[string]float64{"photojournalism": x.profile}
		}
		rs = append(rs, r)
	}
	if err := st.Save(rs); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, r := range rs {
		ids[r.Photo.Path] = r.Photo.ID
	}
	return st, ids
}

func paths(ps []Photo) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Path)
	}
	return out
}

// A profile's sort is named after it; only a name a profile can have
// makes one (the name goes into the query).
func TestProfileSortName(t *testing.T) {
	if got := ProfileSort("photo-journalism"); got != "aesthetic:photo-journalism" {
		t.Fatalf("ProfileSort: %q", got)
	}
	for sort, want := range map[string]string{
		"aesthetic:photo-journalism": "photo-journalism", "aesthetic:a1": "a1",
		"aesthetic": "", "aesthetic:": "", "overall": "", "": "", "aesthetic:general": "",
		"aesthetic:Photo": "", "aesthetic:x' OR 1=1 --": "", "aesthetic:a b": "", "aesthetic:a,b": "", "aesthetic:-a": "",
	} {
		got, ok := SortProfile(sort)
		if got != want || ok != (want != "") {
			t.Errorf("SortProfile(%q) = %q, %v; want %q", sort, got, ok, want)
		}
	}
}

// Sorting by a profile lists the photos by that profile's score, highest
// first, whatever the general taste makes of them; a photo the profile has
// no score for comes last and is not left out. The filters apply as with
// any sort, also when the photos are read through an album's folders.
func TestBrowseSortsByProfile(t *testing.T) {
	st, _ := sortFixture(t)
	by := ProfileSort("photojournalism")
	for _, c := range []struct {
		f    Filter
		want []string
	}{
		{Filter{Sort: by}, []string{"/b/4.jpg", "/c/5.jpg", "/a/2.jpg", "/c2/6.jpg", "/a/1.jpg", "/a/sub/3.jpg"}},
		{Filter{Sort: by, Mono: "only"}, []string{"/c/5.jpg", "/c2/6.jpg", "/a/1.jpg", "/a/sub/3.jpg"}},
		{Filter{Sort: by, Dirs: []string{"/a"}, DirsByPath: true}, []string{"/a/2.jpg", "/a/1.jpg", "/a/sub/3.jpg"}},
		{Filter{Sort: by, Dirs: []string{"/a", "/c"}}, []string{"/c/5.jpg", "/a/2.jpg", "/a/1.jpg", "/a/sub/3.jpg"}},
		{Filter{Sort: by, Limit: 2, Offset: 2}, []string{"/a/2.jpg", "/c2/6.jpg"}},
		// the general taste's sort is as it was
		{Filter{Sort: "aesthetic"}, []string{"/a/1.jpg", "/a/2.jpg", "/a/sub/3.jpg", "/b/4.jpg", "/c/5.jpg", "/c2/6.jpg"}},
		// a profile there is none of (removed since the link was made): as any unknown sort, by overall
		{Filter{Sort: ProfileSort("fashion")}, []string{"/c2/6.jpg", "/b/4.jpg", "/a/2.jpg", "/c/5.jpg", "/a/sub/3.jpg", "/a/1.jpg"}},
	} {
		ps, total, err := st.Browse(c.f)
		if err != nil {
			t.Fatalf("%+v: %v", c.f, err)
		}
		if got := paths(ps); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v:\n got %v\nwant %v", c.f, got, c.want)
		}
		if c.f.Limit == 0 && total != len(c.want) {
			t.Errorf("%+v: total %d, want %d", c.f, total, len(c.want))
		}
	}
	// stacked pages take the same order
	ps, _, _, err := st.BrowsePage(Filter{Sort: by, Stacked: true, Mono: "only"})
	if err != nil || !reflect.DeepEqual(paths(ps), []string{"/c/5.jpg", "/c2/6.jpg", "/a/1.jpg", "/a/sub/3.jpg"}) {
		t.Errorf("stacked: %v %v", paths(ps), err)
	}
}

// An album's cover under a profile's sort is its photo the profile scores
// highest: for an album's subfolders, for folders apart, and for folders
// one inside another; an album whose only matching photo has no profile
// score still shows it.
func TestBestMatchesByProfile(t *testing.T) {
	st, _ := sortFixture(t)
	by := ProfileSort("photojournalism")
	// a profile's sort does not go by the comparator given (a Photo does not
	// carry the profile's score): this one would pick each album's worst
	general := func(a, b Photo) bool { return a.Aesthetic.Float64 < b.Aesthetic.Float64 }
	for _, c := range []struct {
		name   string
		f      Filter
		groups [][]string
		sizes  []int
		want   []string
	}{
		{"nested", Filter{Sort: by}, [][]string{{"/a"}, {"/a/sub"}, {"/b"}, {"/c", "/c2"}}, []int{3, 1, 1, 2},
			[]string{"/a/2.jpg", "/a/sub/3.jpg", "/b/4.jpg", "/c/5.jpg"}},
		{"nested, filtered", Filter{Sort: by, Mono: "only"}, [][]string{{"/a"}, {"/a/sub"}, {"/b"}, {"/c", "/c2"}}, []int{3, 1, 1, 2},
			[]string{"/a/1.jpg", "/a/sub/3.jpg", "", "/c/5.jpg"}},
		{"apart", Filter{Sort: by}, [][]string{{"/a/sub"}, {"/b"}, {"/c", "/c2"}}, []int{1, 1, 2},
			[]string{"/a/sub/3.jpg", "/b/4.jpg", "/c/5.jpg"}},
		{"subfolders", Filter{Sort: by}, [][]string{{"/a"}, {"/b"}, {"/c"}, {"/c2"}}, []int{3, 1, 1, 1},
			[]string{"/a/2.jpg", "/b/4.jpg", "/c/5.jpg", "/c2/6.jpg"}},
		{"general", Filter{Sort: "aesthetic"}, [][]string{{"/a"}, {"/b"}, {"/c", "/c2"}}, []int{3, 1, 2},
			[]string{"/a/1.jpg", "/b/4.jpg", "/c/5.jpg"}},
		// a profile there is none of: as any unknown sort, each album's best overall
		{"none such", Filter{Sort: ProfileSort("fashion"), Mono: "only"}, [][]string{{"/a"}, {"/a/sub"}, {"/b"}, {"/c", "/c2"}}, []int{3, 1, 1, 2},
			[]string{"/a/sub/3.jpg", "/a/sub/3.jpg", "", "/c2/6.jpg"}},
	} {
		got, err := st.BestMatches(c.f, c.groups, c.sizes, general)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for i, p := range got {
			name := ""
			if p != nil {
				name = p.Path
			}
			if name != c.want[i] {
				t.Errorf("%s, group %v: %q, want %q", c.name, c.groups[i], name, c.want[i])
			}
		}
	}
}

// A score of 0 is a score: the photo comes before one the profile has no
// score for, where photos are compared one by one too.
func TestBestMatchByProfileScoreOfZero(t *testing.T) {
	st, _ := sortFixture(t)
	zero := &Result{Photo: Photo{Path: "/a/sub/7.jpg", Size: 1, MTime: 1, Fingerprint: "7", Overall: 5, Version: SchemaVersion},
		ProfileScores: map[string]float64{"photojournalism": 0}}
	if err := st.Save([]*Result{zero}); err != nil {
		t.Fatal(err)
	}
	for name, groups := range map[string][][]string{"nested": {{"/a/sub"}, {"/a"}}, "apart": {{"/a/sub"}, {"/b"}}} {
		got, err := st.BestMatches(Filter{Sort: ProfileSort("photojournalism")}, groups, []int{2, 4}, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got[0] == nil || got[0].Path != "/a/sub/7.jpg" {
			t.Errorf("%s: the best of /a/sub is %+v, want the photo scored 0", name, got[0])
		}
	}
	ps, _, err := st.Browse(Filter{Sort: ProfileSort("photojournalism"), Dirs: []string{"/a/sub"}})
	if err != nil || !reflect.DeepEqual(paths(ps), []string{"/a/sub/7.jpg", "/a/sub/3.jpg"}) {
		t.Errorf("the page: %v %v", paths(ps), err)
	}
}

// ProfileScoresOf gives a profile's score of each photo asked for that
// has one.
func TestProfileScoresOf(t *testing.T) {
	st, ids := sortFixture(t)
	got, err := st.ProfileScoresOf("photojournalism", []int64{ids["/b/4.jpg"], ids["/a/sub/3.jpg"], ids["/a/1.jpg"], 9999})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[int64]float64{ids["/b/4.jpg"]: 9, ids["/a/1.jpg"]: 2}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// many ids: asked for in batches, the last as the first
	var many []int64
	for i := int64(1); i <= 2500; i++ {
		many = append(many, 10000+i)
	}
	for _, id := range ids {
		many = append(many, id)
	}
	if got, err := st.ProfileScoresOf("photojournalism", many); err != nil || len(got) != 5 {
		t.Fatalf("many: %d scores, %v", len(got), err)
	}
	if got, err := st.ProfileScoresOf("photojournalism", nil); err != nil || len(got) != 0 {
		t.Fatalf("none: %v %v", got, err)
	}
}

// Bursts and duplicates under a profile's sort come in the order of each
// group's best member by that profile's score, groups none of whose
// members it scored last: unfiltered, with a filter checked group by
// group, and with one found from the photos.
func TestGroupPageByProfile(t *testing.T) {
	st, ps := groupFixture(t)
	if _, err := st.RebuildGroups(context.Background(), GroupOptions{Gap: 3, Hamming: 6}); err != nil {
		t.Fatal(err)
	}
	mustProfile(t, st, "Photojournalism")
	// its own scores, unlike the general ones; every seventh photo has none
	score := map[int64]float64{}
	for i, p := range ps {
		if i%7 == 3 {
			continue
		}
		score[p.ID] = float64((i*37)%101) / 10
		if _, err := st.DB.Exec(`INSERT INTO profile_scores (photo_id, profile, score) VALUES (?, 'photojournalism', ?)`, p.ID, score[p.ID]); err != nil {
			t.Fatal(err)
		}
	}
	byID := map[int64]Photo{}
	for _, p := range ps {
		byID[p.ID] = p
	}
	filters := []struct {
		name string
		f    Filter
		keep func(Photo) bool
	}{
		{"none", Filter{}, func(Photo) bool { return true }},
		{"overall", Filter{MinOverall: 12}, func(p Photo) bool { return p.Overall >= 12 }},
		{"camera", Filter{Camera: "NIKON D810"}, func(p Photo) bool { return p.CameraModel == "NIKON D810" }},
	}
	for _, kind := range []int{GroupBurst, GroupDuplicate} {
		for _, fl := range filters {
			name := fmt.Sprintf("kind%d/%s", kind, fl.name)
			rows, err := st.DB.Query(`SELECT id, members FROM photo_groups WHERE kind = ? AND size >= 2`, kind)
			if err != nil {
				t.Fatal(err)
			}
			type g struct {
				id   int64
				best float64
			}
			var want []g
			for rows.Next() {
				var id int64
				var m string
				if err := rows.Scan(&id, &m); err != nil {
					t.Fatal(err)
				}
				var ids []int64
				json.Unmarshal([]byte(m), &ids)
				best, keep := -1.0, false
				for _, pid := range ids {
					if v, ok := score[pid]; ok && v > best {
						best = v
					}
					keep = keep || fl.keep(byID[pid])
				}
				if keep {
					want = append(want, g{id, best})
				}
			}
			rows.Close()
			f := fl.f
			f.Sort, f.Limit = ProfileSort("photojournalism"), 7
			var got []g
			seen := map[int64]bool{}
			for page := 0; ; page++ {
				f.Offset = page * f.Limit
				gs, info, err := st.GroupPage(kind, f, 2, false)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				for _, x := range gs {
					if seen[x.ID] {
						t.Fatalf("%s: group %d listed twice", name, x.ID)
					}
					seen[x.ID] = true
					best := -1.0
					var m string
					st.DB.QueryRow(`SELECT members FROM photo_groups WHERE kind = ? AND id = ?`, kind, x.ID).Scan(&m)
					var ids []int64
					json.Unmarshal([]byte(m), &ids)
					for _, pid := range ids {
						if v, ok := score[pid]; ok && v > best {
							best = v
						}
					}
					got = append(got, g{x.ID, best})
				}
				if !info.More {
					break
				}
			}
			if len(got) != len(want) || len(got) < 10 {
				t.Fatalf("%s: %d groups listed, want %d", name, len(got), len(want))
			}
			unscored := 0
			for i := 1; i < len(got); i++ {
				if got[i].best > got[i-1].best {
					t.Fatalf("%s: group %d (best %.1f) after group %d (best %.1f)", name, got[i].id, got[i].best, got[i-1].id, got[i-1].best)
				}
				if got[i].best < 0 {
					unscored++
				}
			}
			if fl.name == "none" && kind == GroupBurst && unscored == 0 {
				t.Logf("%s: no group without a scored member in the fixture", name)
			}
		}
	}
	// a filter found from the photos (an album's folder): the same first page as unfiltered
	all, _, err := st.GroupPage(GroupBurst, Filter{Sort: ProfileSort("photojournalism"), Limit: 7}, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	album, _, err := st.GroupPage(GroupBurst, Filter{Sort: ProfileSort("photojournalism"), Dirs: []string{"/p"}, DirsByPath: true, Limit: 7}, 2, false)
	if err != nil || len(album) != len(all) || len(all) != 7 {
		t.Fatalf("an album's bursts: %d, all: %d, %v", len(album), len(all), err)
	}
	for i := range all {
		if all[i].ID != album[i].ID {
			t.Fatalf("an album's bursts: group %d at %d, want %d", album[i].ID, i, all[i].ID)
		}
	}
	gone, _, err := st.GroupPage(GroupBurst, Filter{Sort: ProfileSort("fashion"), Limit: 7}, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	plain, _, err := st.GroupPage(GroupBurst, Filter{Limit: 7}, 2, false)
	if err != nil || len(plain) != len(gone) {
		t.Fatalf("plain: %d, gone: %d, %v", len(plain), len(gone), err)
	}
	for i := range plain {
		if plain[i].ID != gone[i].ID {
			t.Fatalf("a profile there is none of: group %d at %d, want %d (by overall)", gone[i].ID, i, plain[i].ID)
		}
	}
}
