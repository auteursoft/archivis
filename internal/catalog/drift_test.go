package catalog

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/auteursoft/archivis/internal/ml"
	"github.com/auteursoft/archivis/internal/store"
	"github.com/auteursoft/archivis/internal/vindex"
)

// driftPeople catalogues faces of three people (directions 0, 1 and 2):
// Ada's and Bob's named by hand, Carol's not; plus one of Carol's named
// Ada by mistake, and one of Ada's named Bob. It returns the face ids by
// who they really are.
func driftPeople(t *testing.T, c *Catalog) (ada, bob, carol []int64, carolAsAda, adaAsBob int64) {
	t.Helper()
	rng := rand.New(rand.NewSource(5))
	face := func(dir int) []float32 {
		v := make([]float32, 512)
		for i := range v {
			v[i] = float32(0.01 * rng.NormFloat64())
		}
		v[dir] += 1
		return ml.Normalize(v)
	}
	var rs []*store.Result
	who := []int{}
	add := func(dir int) {
		i := len(rs)
		r := photo(fmt.Sprintf("/p/%d.jpg", i), 3, -1)
		r.Photo.FaceCount = 1
		r.Faces = []store.Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: vindex.EncodeF16(face(dir))}}
		rs = append(rs, r)
		who = append(who, dir)
	}
	for i := 0; i < 6; i++ {
		add(0)
	}
	for i := 0; i < 5; i++ {
		add(1)
	}
	for i := 0; i < 8; i++ {
		add(2)
	}
	add(2) // to be named Ada
	add(0) // to be named Bob
	if err := c.Store.Save(rs); err != nil {
		t.Fatal(err)
	}
	if err := c.Refresh(); err != nil {
		t.Fatal(err)
	}
	var faces []int64
	for _, r := range rs {
		fs, err := c.Store.FacesForPhoto(r.Photo.ID)
		if err != nil || len(fs) != 1 {
			t.Fatal(err)
		}
		faces = append(faces, fs[0].ID)
	}
	n := len(faces)
	for i, f := range faces[:n-2] {
		switch who[i] {
		case 0:
			ada = append(ada, f)
		case 1:
			bob = append(bob, f)
		default:
			carol = append(carol, f)
		}
	}
	carolAsAda, adaAsBob = faces[n-2], faces[n-1]
	if _, err := c.Store.LabelFaces("Ada", append(append([]int64{}, ada...), carolAsAda)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Store.LabelFaces("Bob", append(append([]int64{}, bob...), adaAsBob)); err != nil {
		t.Fatal(err)
	}
	return
}

// A face named by mistake is found: one of Carol's named Ada is unlike
// Ada's others, and it is what made Carol's unnamed faces auto-labelled
// Ada; one of Ada's named Bob looks more like Ada. Taking the name off and
// matching again undoes the auto-labels it caused; a face kept by an admin
// is not listed again.
func TestSuspectLabels(t *testing.T) {
	c := open(t)
	ada, _, carol, carolAsAda, adaAsBob := driftPeople(t, c)
	o := DefaultMatch
	if n, err := c.AutoMatch(o); err != nil || n != len(carol) {
		t.Fatalf("auto-labelled %d faces (%v), want Carol's %d, drawn by the misnamed face", n, err, len(carol))
	}
	sus, err := c.SuspectLabels(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(sus) != 2 {
		t.Fatalf("suspects: %+v", sus)
	}
	got := map[int64]SuspectLabel{}
	for _, s := range sus {
		got[s.FaceID] = s
	}
	cs, ab := got[carolAsAda], got[adaAsBob]
	if cs.Person != "Ada" || !cs.Exemplar || cs.AutoLabels != len(carol) || cs.LikeID != 0 || len(cs.Reasons) == 0 || cs.PhotoID == 0 {
		t.Fatalf("Carol's face named Ada: %+v", cs)
	}
	if ab.Person != "Bob" || ab.Like != "Ada" || ab.LikeSim <= ab.Own {
		t.Fatalf("Ada's face named Bob: %+v", ab)
	}
	if sus[0].FaceID != adaAsBob {
		t.Fatalf("one that looks like someone else is not first: %+v", sus)
	}
	for _, a := range ada {
		if _, bad := got[a]; bad {
			t.Fatalf("one of Ada's own faces is suspect: %+v", got[a])
		}
	}
	// the name comes off, matching again drops what it caused
	if err := c.Store.UnassignFaces([]int64{carolAsAda}); err != nil {
		t.Fatal(err)
	}
	if n, err := c.AutoMatch(o); err != nil || n != 0 {
		t.Fatalf("after the fix, auto-labelled %d (%v)", n, err)
	}
	if auto, _ := c.Store.AutoLabelled(); len(auto) != 0 {
		t.Fatalf("auto-labels left: %v", auto)
	}
	// kept by an admin: not listed while named the same
	p, _ := c.Store.PersonByName("Bob")
	if err := c.Store.KeepLabel(adaAsBob, p.ID, "root"); err != nil {
		t.Fatal(err)
	}
	if sus, _ := c.SuspectLabels(o); len(sus) != 0 {
		t.Fatalf("a kept face is listed: %+v", sus)
	}
	q, _ := c.Store.PersonByName("Ada")
	c.Store.AssignFaces(q.ID, []int64{adaAsBob}, "manual", nil) // renamed: the keep no longer applies…
	c.Store.AssignFaces(p.ID, []int64{adaAsBob}, "manual", nil) // …even once named Bob again
	if kept, _ := c.Store.KeptLabels(); kept[adaAsBob] != p.ID {
		t.Fatalf("kept: %v", kept)
	}
}

// Matching follows the settings.
func TestMatchFromSettings(t *testing.T) {
	v := store.DefaultSettings
	v.MatchThreshold, v.MatchMargin = 60, 12
	o := MatchFromSettings(v)
	if o.Threshold != 0.6 || o.Margin != 0.12 || o.MaxPerPerson != DefaultMatch.MaxPerPerson {
		t.Fatalf("%+v", o)
	}
	if d := MatchFromSettings(store.DefaultSettings); d.Threshold != DefaultMatch.Threshold || d.Margin != DefaultMatch.Margin {
		t.Fatalf("defaults: %+v, want %+v", d, DefaultMatch)
	}
}

// A face alike enough to match the person, but far less alike than the
// person's other named faces are to each other, is listed as an odd one
// out (not for the match threshold, which it passes).
func TestSuspectLabelsOddOneOut(t *testing.T) {
	c := open(t)
	rng := rand.New(rand.NewSource(8))
	face := func(mix float32) []byte {
		v := make([]float32, 512)
		for i := range v {
			v[i] = float32(0.01 * rng.NormFloat64())
		}
		v[0] += 1
		v[3] += mix
		return vindex.EncodeF16(ml.Normalize(v))
	}
	var rs []*store.Result
	for i, mix := range []float32{0, 0, 0, 0, 0, 0.9} {
		r := photo(fmt.Sprintf("/o/%d.jpg", i), 3, -1)
		r.Photo.FaceCount = 1
		r.Faces = []store.Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: face(mix)}}
		rs = append(rs, r)
	}
	if err := c.Store.Save(rs); err != nil {
		t.Fatal(err)
	}
	if err := c.Refresh(); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, r := range rs {
		fs, _ := c.Store.FacesForPhoto(r.Photo.ID)
		ids = append(ids, fs[0].ID)
	}
	c.Store.LabelFaces("Ada", ids)
	sus, err := c.SuspectLabels(DefaultMatch)
	if err != nil {
		t.Fatal(err)
	}
	if len(sus) != 1 || sus[0].FaceID != ids[5] || sus[0].Own < DefaultMatch.Threshold || len(sus[0].Reasons) != 1 {
		t.Fatalf("suspects: %+v", sus)
	}
}

// A face named by mistake "looks like" someone as matching would take it:
// by that person's best example, however few named faces they have, not
// by the average of them.
func TestSuspectLabelsLikeAMatch(t *testing.T) {
	c := open(t)
	rng := rand.New(rand.NewSource(11))
	face := func(dir int) []byte {
		v := make([]float32, 512)
		for i := range v {
			v[i] = float32(0.01 * rng.NormFloat64())
		}
		v[dir] += 1
		return vindex.EncodeF16(ml.Normalize(v))
	}
	// Ada: 6 faces (direction 0); Dan: one named face (4); Eve: 5 faces
	// in as many directions (5 to 9), so her average is like none of them;
	// one of Dan's and one like Eve's first named Ada by mistake
	dirs := []int{0, 0, 0, 0, 0, 0, 4, 5, 6, 7, 8, 9, 4, 5}
	var rs []*store.Result
	for i, d := range dirs {
		r := photo(fmt.Sprintf("/m/%d.jpg", i), 3, -1)
		r.Photo.FaceCount = 1
		r.Faces = []store.Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: face(d)}}
		rs = append(rs, r)
	}
	if err := c.Store.Save(rs); err != nil {
		t.Fatal(err)
	}
	if err := c.Refresh(); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, r := range rs {
		fs, _ := c.Store.FacesForPhoto(r.Photo.ID)
		ids = append(ids, fs[0].ID)
	}
	c.Store.LabelFaces("Ada", append(append([]int64{}, ids[:6]...), ids[12], ids[13]))
	c.Store.LabelFaces("Dan", ids[6:7])
	c.Store.LabelFaces("Eve", ids[7:12])
	sus, err := c.SuspectLabels(DefaultMatch)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]SuspectLabel{}
	for _, s := range sus {
		got[s.FaceID] = s
	}
	if s := got[ids[12]]; s.Like != "Dan" || s.LikeSim < DefaultMatch.Threshold {
		t.Errorf("Dan's face named Ada (Dan has one named face): %+v", s)
	}
	if s := got[ids[13]]; s.Like != "Eve" || s.LikeSim < 0.9 {
		t.Errorf("Eve's face named Ada (like one of hers, not her average): %+v", s)
	}
	for _, a := range ids[:6] {
		if s, bad := got[a]; bad {
			t.Errorf("one of Ada's own faces is suspect: %+v", s)
		}
	}
}

// The list of suspect labels is costly on a large catalogue (every named
// face against every other of its person's, and every person's examples),
// and the Models page asks for it on every load: it is worked out once for
// a state of the labels, and again only when something it is made from
// has changed, by whatever hand (the page, the People page, a command or
// an index run in another process): names given or taken off, automatic
// labels, people's names, the faces themselves, the match settings. A
// face kept is left out of the list without working it out again. A list
// from before a change is never returned after it.
func TestSuspectLabelsWorkedOutOncePerState(t *testing.T) {
	c := open(t)
	_, _, carol, carolAsAda, adaAsBob := driftPeople(t, c)
	o := DefaultMatch
	if _, err := c.AutoMatch(o); err != nil {
		t.Fatal(err)
	}
	runs := 0
	// list asks for the list, twice: worked out anew the first time if
	// changed says so, and never the second time
	list := func(what string, changed bool, o MatchOptions) map[int64]SuspectLabel {
		t.Helper()
		if changed {
			runs++
		}
		var first []SuspectLabel
		for i := range 2 {
			sus, err := c.SuspectLabels(o)
			if err != nil {
				t.Fatal(err)
			}
			if c.suspectRuns != runs {
				t.Fatalf("%s (asked %d times): the list was worked out %d times, not %d", what, i+1, c.suspectRuns, runs)
			}
			if i == 0 {
				first = sus
				continue
			}
			if fmt.Sprintf("%+v", sus) != fmt.Sprintf("%+v", first) {
				t.Fatalf("%s: the list kept differs:\n%+v\n%+v", what, first, sus)
			}
			for j := range sus { // what a caller does to its list stays its own
				sus[j].Person, sus[j].Reasons = "changed by the caller", nil
			}
		}
		got := map[int64]SuspectLabel{}
		for _, s := range first {
			if s.PhotoID == 0 || s.PhotoID != c.PhotoOfFace(s.FaceID) {
				t.Fatalf("%s: face %d is of photo %d, listed with %d", what, s.FaceID, c.PhotoOfFace(s.FaceID), s.PhotoID)
			}
			got[s.FaceID] = s
		}
		return got
	}
	got := list("at first", true, o)
	if len(got) != 2 || got[carolAsAda].AutoLabels != len(carol) || got[adaAsBob].Like != "Ada" {
		t.Fatalf("suspects: %+v", got)
	}
	if got = list("nothing changed", false, o); len(got) != 2 || got[carolAsAda].Person != "Ada" {
		t.Fatalf("suspects: %+v", got)
	}
	// a refresh that finds nothing new changes nothing
	if err := c.Refresh(); err != nil {
		t.Fatal(err)
	}
	list("after a refresh with nothing new", false, o)
	// the match settings
	strict := o
	strict.Margin = 0.99
	if got = list("a wider margin", true, strict); got[adaAsBob].LikeID != 0 {
		t.Fatalf("with a margin nobody has: %+v", got[adaAsBob])
	}
	list("the settings as before", true, o)
	// a person's name
	ada, _ := c.Store.PersonByName("Ada")
	if err := c.Store.RenamePerson(ada.ID, "Ada L"); err != nil {
		t.Fatal(err)
	}
	if got = list("a person renamed", true, o); got[carolAsAda].Person != "Ada L" || got[adaAsBob].Like != "Ada L" {
		t.Fatalf("after renaming Ada: %+v", got)
	}
	// automatic labels
	if err := c.Store.ClearAutoLabels(0); err != nil {
		t.Fatal(err)
	}
	if got = list("automatic labels cleared", true, o); got[carolAsAda].AutoLabels != 0 {
		t.Fatalf("no automatic labels, yet: %+v", got[carolAsAda])
	}
	// the faces themselves: Ada's face named Bob is found anew, and now
	// looks like Bob's (its photo indexed again: the name is carried, and
	// being the newest face it has the same number)
	bob, _ := c.Store.PersonByName("Bob")
	p, err := c.Store.Photo(c.PhotoOfFace(adaAsBob))
	if err != nil || p == nil {
		t.Fatal(p, err)
	}
	v := make([]float32, 512)
	v[1] = 1
	again := &store.Result{Photo: *p, Faces: []store.Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: vindex.EncodeF16(v)}}}
	if err := c.Store.Save([]*store.Result{again}); err != nil {
		t.Fatal(err)
	}
	if again.Faces[0].ID != adaAsBob || again.Faces[0].PersonID.Int64 != bob.ID {
		t.Fatalf("the face found anew: %d (was %d), named %+v", again.Faces[0].ID, adaAsBob, again.Faces[0].PersonID)
	}
	list("saved, not yet loaded", false, o) // the faces loaded are as before
	if err := c.Refresh(); err != nil {
		t.Fatal(err)
	}
	if got = list("a face changed", true, o); len(got) != 1 || got[carolAsAda].FaceID == 0 {
		t.Fatalf("the face looks like Bob's now, yet: %+v", got)
	}
	// a face kept
	if err := c.Store.KeepLabel(carolAsAda, ada.ID, "root"); err != nil {
		t.Fatal(err)
	}
	if got = list("a face kept", false, o); len(got) != 0 { // only left out of the list
		t.Fatalf("after keeping Carol's face named Ada: %+v", got)
	}
	// a name taken off, and given
	if err := c.Store.UnassignFaces([]int64{again.Faces[0].ID}); err != nil {
		t.Fatal(err)
	}
	list("a name taken off", true, o)
	if _, err := c.Store.LabelFaces("Ada L", []int64{again.Faces[0].ID}); err != nil {
		t.Fatal(err)
	}
	if got = list("a name given", true, o); len(got) != 1 || got[adaAsBob].Like != "Bob" {
		t.Fatalf("a face like Bob's named Ada: %+v", got)
	}
}

// A face kept by an admin stays kept when its photo is deleted and comes
// back: found again, it is named as it was and looks as unlike the
// person's others as it did, and it is not listed as suspect again.
func TestSuspectLabelsKeptThroughDeleteAndRestore(t *testing.T) {
	c := open(t)
	_, _, _, carolAsAda, _ := driftPeople(t, c)
	o := DefaultMatch
	listed := func(face int64) bool {
		t.Helper()
		if err := c.Refresh(); err != nil {
			t.Fatal(err)
		}
		sus, err := c.SuspectLabels(o)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range sus {
			if s.FaceID == face {
				return true
			}
		}
		return false
	}
	if !listed(carolAsAda) {
		t.Fatal("Carol's face named Ada is not suspect")
	}
	ada, _ := c.Store.PersonByName("Ada")
	if err := c.Store.KeepLabel(carolAsAda, ada.ID, "root"); err != nil {
		t.Fatal(err)
	}
	if listed(carolAsAda) {
		t.Fatal("a kept face is listed")
	}
	// its photo is deleted, and catalogued again as the index finds it
	p, err := c.Store.Photo(c.PhotoOfFace(carolAsAda))
	if err != nil || p == nil {
		t.Fatal(p, err)
	}
	fs, err := c.Store.FacesForPhoto(p.ID)
	if err != nil || len(fs) != 1 {
		t.Fatal(fs, err)
	}
	if err := c.Store.SetFlag(0, p.ID, store.FlagDelete); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Store.MovedToDelete(p.ID, p.Path, "/trash/carol.jpg", "root"); err != nil {
		t.Fatal(err)
	}
	if listed(carolAsAda) {
		t.Fatal("a face of a photo deleted is listed")
	}
	again := &store.Result{Photo: *p, Faces: []store.Face{{X1: .1, Y1: .1, X2: .3, Y2: .4, Score: .9, Embedding: fs[0].Embedding}}}
	if err := c.Store.Save([]*store.Result{again}); err != nil {
		t.Fatal(err)
	}
	back := again.Faces[0]
	if back.PersonID.Int64 != ada.ID || back.PersonSource.String != "manual" {
		t.Fatalf("the face found again is named %+v", back.PersonID)
	}
	if listed(back.ID) {
		t.Fatalf("the face kept as Ada (was %d, now %d) is listed as suspect again after its photo was deleted and restored", carolAsAda, back.ID)
	}
}
