package xmp

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// allRegions reads every face region, Archivis's included, as another
// tool would.
func allRegions(t *testing.T, b []byte) []region {
	t.Helper()
	doc, err := parseDoc(b)
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	var out []region
	var walk func(*xel)
	walk = func(e *xel) {
		if e.is(nsMWGRS, "RegionList") {
			if l := listOf(e); l != nil {
				for _, li := range l.elems() {
					out = append(out, readRegion(li))
				}
			}
			return
		}
		for _, c := range e.elems() {
			walk(c)
		}
	}
	walk(doc)
	return out
}

func allKeywords(t *testing.T, b []byte) (subject, added []string) {
	t.Helper()
	doc, err := parseDoc(b)
	if err != nil {
		t.Fatal(err)
	}
	if s := doc.find(func(e *xel) bool { return e.is(nsDC, "subject") }); s != nil {
		subject = listValues(listOf(s))
	}
	if a := doc.find(func(e *xel) bool { return e.is(nsArchivis, "Keywords") }); a != nil {
		added = listValues(listOf(a))
	}
	return
}

func near6(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }

func sameBox(a *Box, b Box) bool {
	return a != nil && near6(a.X, b.X) && near6(a.Y, b.Y) && near6(a.W, b.W) && near6(a.H, b.H)
}

var (
	ada = Face{Name: "Ada", Stored: Box{0.1, 0.2, 0.2, 0.3}, Shown: Box{0.5, 0.1, 0.3, 0.2}}
	bob = Face{Name: "Bob", Stored: Box{0.6, 0.5, 0.1, 0.1}, Shown: Box{0.4, 0.6, 0.1, 0.1}}
	// a photo stored landscape and shown portrait (a quarter turn)
	turned = func(fs ...Face) Names { return Names{Faces: fs, Stored: [2]int{4000, 3000}, Shown: [2]int{3000, 4000}} }
)

// A new sidecar: the faces as regions on the photo as stored, with its
// stored dimensions; the names as keywords; all marked as Archivis's, so
// that reading it finds nothing the file says.
func TestMergeNewSidecar(t *testing.T) {
	out, w, err := Merge(nil, turned(ada, bob))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(w.Faces, []string{"Ada", "Bob"}) || !reflect.DeepEqual(w.Keywords, []string{"Ada", "Bob"}) || len(w.Kept) != 0 {
		t.Fatalf("%+v", w)
	}
	rs := allRegions(t, out)
	if len(rs) != 2 || rs[0].name != "Ada" || rs[0].typ != "Face" || !rs[0].ours || !sameBox(rs[0].area, ada.Stored) || !sameBox(rs[1].area, bob.Stored) {
		t.Fatalf("regions %+v\n%s", rs, out)
	}
	for _, want := range []string{`stDim:w="4000" stDim:h="3000" stDim:unit="pixel"`, `stArea:x="0.2" stArea:y="0.35" stArea:w="0.2" stArea:h="0.3" stArea:unit="normalized"`,
		"<?xpacket begin=", `<?xpacket end="w"?>`, `xmlns:mwg-rs="http://www.metadataworkinggroup.com/schemas/regions/"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if s, a := allKeywords(t, out); !reflect.DeepEqual(s, []string{"Ada", "Bob"}) || !reflect.DeepEqual(a, s) {
		t.Fatalf("keywords %q, added %q", s, a)
	}
	if m, err := ParsePacket(out); err != nil || !m.Empty() {
		t.Fatalf("read back as the file's own: %+v %v", m, err)
	}
	// written again: the same
	again, _, err := Merge(out, turned(ada, bob))
	if err != nil || string(again) != string(out) {
		t.Fatalf("not idempotent:\n%s\n---\n%s", out, again)
	}
}

// A sidecar another tool wrote keeps all it says; where it names a person,
// or a face, already, its name stands; Archivis's other names are added.
func TestMergeKeepsTheFiles(t *testing.T) {
	grace := Face{Name: "Grace", Stored: Box{0.41, 0.26, 0.2, 0.3}} // on Ada Lovelace's face (centre .5,.4)
	alan := Face{Name: "Alan Turing", Stored: Box{0.8, 0.8, 0.1, 0.1}}
	lovelace := Face{Name: "ada lovelace", Stored: Box{0.0, 0.0, 0.05, 0.05}}
	walker := Face{Name: "Dog Walker", Stored: Box{0.05, 0.05, 0.1, 0.1}} // on Rex the dog's area: a pet's doesn't count
	plain := Names{Faces: []Face{lovelace, grace, alan, walker}, Stored: [2]int{4000, 3000}, Shown: [2]int{4000, 3000}}
	out, w, err := Merge([]byte(lightroom), plain)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(w.Faces, []string{"Alan Turing", "Dog Walker"}) || !reflect.DeepEqual(w.Kept, []string{"ada lovelace", "Grace"}) {
		t.Fatalf("%+v", w)
	}
	before, _ := ParsePacket([]byte(lightroom))
	after, err := ParsePacket(out)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("what the file says changed:\n%+v\n%+v\n%s", before, after, out)
	}
	rs := allRegions(t, out)
	if len(rs) != 4 || rs[0].name != "Ada Lovelace" || rs[1].name != "Rex" || rs[2].name != "Alan Turing" || !rs[2].ours || rs[0].ours {
		t.Fatalf("%+v", rs)
	}
	if strings.Contains(string(out), "AppliedToDimensions") {
		t.Fatal("dimensions added to regions measured on others")
	}
	if s, a := allKeywords(t, out); !reflect.DeepEqual(s, []string{"protest", "Paris", "Protest", "Alan Turing", "Dog Walker"}) || !reflect.DeepEqual(a, []string{"Alan Turing", "Dog Walker"}) {
		t.Fatalf("keywords %q, added %q", s, a)
	}
	for _, want := range []string{`xmp:Rating="4"`, `<dc:creator><rdf:Seq><rdf:li>Jo Photographer</rdf:li></rdf:Seq></dc:creator>`,
		`<rdf:li xml:lang="fr">Manif</rdf:li>`, `x:xmptk="Adobe XMP Core 7.0"`, `mwg-rs:Name="Rex" mwg-rs:Type="Pet"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("lost %q", want)
		}
	}
	// Archivis's names go (those it recorded writing); the file is as it was
	gone, w, err := Merge(out, Names{Wrote: w.Faces})
	if err != nil || len(w.Faces) != 0 || len(w.Keywords) != 0 {
		t.Fatal(w, err)
	}
	if after, _ := ParsePacket(gone); !reflect.DeepEqual(before, after) || strings.Contains(string(gone), "Alan Turing") || strings.Contains(string(gone), "archivis") {
		t.Fatalf("not as it was:\n%s", gone)
	}
	// declarations it added and no longer uses go; the file's own stay,
	// used or not, and a sidecar Archivis has nothing in is not changed
	unused := strings.Replace(lightroom, `xmlns:xmp="http://ns.adobe.com/xap/1.0/"`, `xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmlns:stDim="http://ns.adobe.com/xap/1.0/sType/Dimensions#"`, 1)
	if same, _, _ := Merge([]byte(unused), Names{}); string(same) != unused {
		t.Fatalf("changed:\n%s", same)
	}
	if !strings.Contains(string(gone), `xmlns:mwg-rs=`) || !strings.Contains(string(gone), `xmlns:stArea=`) {
		t.Fatal("the file's own declarations went")
	}
}

// Renamed and unnamed in Archivis: its regions and keywords follow; a
// keyword the file had before Archivis wrote is the file's.
func TestMergeFollowsChanges(t *testing.T) {
	theirs := strings.Replace(NewSidecar, `<rdf:Description rdf:about=""/>`,
		`<rdf:Description rdf:about="" xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:subject><rdf:Bag><rdf:li>Bob</rdf:li><rdf:li>beach</rdf:li></rdf:Bag></dc:subject></rdf:Description>`, 1)
	out, w, err := Merge([]byte(theirs), turned(ada, bob))
	if err != nil || !reflect.DeepEqual(w.Keywords, []string{"Ada"}) {
		t.Fatal(w, err)
	}
	carol := Face{Name: "Carol", Stored: ada.Stored, Shown: ada.Shown}
	next := turned(carol, bob)
	next.Wrote = w.Faces // as recorded: Ada, Bob
	out, w, _ = Merge(out, next)
	if s, a := allKeywords(t, out); !reflect.DeepEqual(s, []string{"Bob", "beach", "Carol"}) || !reflect.DeepEqual(a, []string{"Carol"}) {
		t.Fatalf("keywords %q, added %q\n%s", s, a, out)
	}
	if rs := allRegions(t, out); len(rs) != 2 || rs[0].name != "Carol" || rs[1].name != "Bob" {
		t.Fatalf("%+v", rs)
	}
	out, _, _ = Merge(out, Names{Wrote: w.Faces})
	if s, a := allKeywords(t, out); !reflect.DeepEqual(s, []string{"Bob", "beach"}) || a != nil {
		t.Fatalf("keywords %q, added %q", s, a)
	}
	if strings.Contains(string(out), "Regions") {
		t.Fatalf("regions left:\n%s", out)
	}
}

// Regions measured on the photo as shown (their dimensions have its shape)
// get Archivis's areas as shown too.
func TestMergeFollowsTheSidecarsFrame(t *testing.T) {
	shown := strings.Replace(NewSidecar, `<rdf:Description rdf:about=""/>`, `<rdf:Description rdf:about=""
    xmlns:mwg-rs="http://www.metadataworkinggroup.com/schemas/regions/" xmlns:stDim="http://ns.adobe.com/xap/1.0/sType/Dimensions#"
    xmlns:stArea="http://ns.adobe.com/xmp/sType/Area#">
   <mwg-rs:Regions rdf:parseType="Resource">
    <mwg-rs:AppliedToDimensions stDim:w="1500" stDim:h="2000" stDim:unit="pixel"/>
    <mwg-rs:RegionList><rdf:Bag><rdf:li rdf:parseType="Resource"><mwg-rs:Name>Zoe</mwg-rs:Name><mwg-rs:Type>Face</mwg-rs:Type>
     <mwg-rs:Area stArea:x="0.9" stArea:y="0.9" stArea:w="0.1" stArea:h="0.1" stArea:unit="normalized"/></rdf:li></rdf:Bag></mwg-rs:RegionList>
   </mwg-rs:Regions>
  </rdf:Description>`, 1)
	out, _, err := Merge([]byte(shown), turned(ada))
	if err != nil {
		t.Fatal(err)
	}
	rs := allRegions(t, out)
	if len(rs) != 2 || !sameBox(rs[1].area, ada.Shown) {
		t.Fatalf("%+v\n%s", rs, out)
	}
	if !strings.Contains(string(out), `stDim:w="1500" stDim:h="2000"`) {
		t.Fatal("their dimensions changed")
	}
}

// Prefixes are the sidecar's: whatever it binds the namespaces to, and a
// new one where it binds Archivis's usual prefix to something else.
func TestMergeUsesTheSidecarsPrefixes(t *testing.T) {
	odd := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><r:RDF xmlns:r="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<r:Description r:about="" xmlns:archivis="urn:something-else" xmlns:reg="http://www.metadataworkinggroup.com/schemas/regions/" archivis:x="1">
 <reg:Regions r:parseType="Resource"><reg:RegionList><r:Bag/></reg:RegionList></reg:Regions>
</r:Description></r:RDF></x:xmpmeta>`
	out, _, err := Merge([]byte(odd), turned(ada))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<reg:Name>Ada</reg:Name>", `<r:li r:parseType="Resource">`, `xmlns:archivis1="` + nsArchivis + `"`, "<archivis1:Written>True</archivis1:Written>", `archivis:x="1"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if rs := allRegions(t, out); len(rs) != 1 || !rs[0].ours {
		t.Fatalf("%+v", rs)
	}
	if again, _, _ := Merge(out, turned(ada)); string(again) != string(out) {
		t.Fatalf("not idempotent:\n%s\n%s", out, again)
	}
}

func TestMergeEscapesAndRefuses(t *testing.T) {
	odd := Face{Name: "O'Brien <\"Bo\"> & co\x00\x07\tsr", Stored: ada.Stored, Shown: ada.Shown}
	out, w, err := Merge(nil, turned(odd))
	if err != nil {
		t.Fatal(err)
	}
	want := `O'Brien <"Bo"> & co sr`
	if rs := allRegions(t, out); len(rs) != 1 || rs[0].name != want || w.Faces[0] != want {
		t.Fatalf("%+v %+v\n%s", rs, w, out)
	}
	if _, w, _ := Merge(nil, turned(Face{Name: " \x01 "})); len(w.Faces) != 0 {
		t.Fatal("a blank name written")
	}
	for name, b := range map[string]string{
		"not XML":   "this is not xml <<",
		"no RDF":    `<x:xmpmeta xmlns:x="adobe:ns:meta/"/>`,
		"UTF-16":    `<?xml version="1.0" encoding="UTF-16"?><x:xmpmeta xmlns:x="adobe:ns:meta/"/>`,
		"a DOCTYPE": `<!DOCTYPE x [<!ENTITY e "boom">]><x:xmpmeta xmlns:x="adobe:ns:meta/"/>`,
		"unclosed":  `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">`,
	} {
		if _, _, err := Merge([]byte(b), turned(ada)); err == nil {
			t.Errorf("%s: written", name)
		}
	}
}

// Everything kept is written back as it was: comments, processing
// instructions, attribute order, entities read and written alike.
func TestTreeRoundTrip(t *testing.T) {
	src := `<?xpacket begin="` + "\ufeff" + `" id="W5M0MpCehiHzreSzNTczkc9d"?>
<!-- made by hand -->
<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
 <rdf:Description rdf:about="" xmlns:dc="http://purl.org/dc/elements/1.1/" dc:format="image/jpeg" dc:rights="A &amp; B &lt;c&gt; &quot;d&quot;">
  <dc:title><rdf:Alt><rdf:li xml:lang="x-default">Tom &amp; Jerry</rdf:li></rdf:Alt></dc:title>
 </rdf:Description>
</rdf:RDF></x:xmpmeta>
<?xpacket end="w"?>`
	doc, err := parseDoc([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(doc.serialize()); got != src {
		t.Fatalf("\n%s\n---\n%s", src, got)
	}
}

// Keywords written as plain text, not a list, are left as they are.
func TestMergeLeavesPlainKeywords(t *testing.T) {
	plain := strings.Replace(NewSidecar, `<rdf:Description rdf:about=""/>`,
		`<rdf:Description rdf:about="" xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:subject>beach</dc:subject></rdf:Description>`, 1)
	out, w, err := Merge([]byte(plain), turned(ada))
	if err != nil || len(w.Keywords) != 0 || !reflect.DeepEqual(w.Faces, []string{"Ada"}) {
		t.Fatal(w, err)
	}
	if !strings.Contains(string(out), "<dc:subject>beach</dc:subject>") || strings.Contains(string(out), "archivis:Keywords") {
		t.Fatalf("%s", out)
	}
}

// Bare: only a sidecar Archivis made, with nothing left in it.
func TestBare(t *testing.T) {
	if !Bare([]byte(NewSidecar)) {
		t.Fatal("a new sidecar")
	}
	if !Bare([]byte(strings.Replace(NewSidecar, `<rdf:Description rdf:about=""/>`, "<!--  -->\n<rdf:Description rdf:about=\"\"/>", 1))) {
		t.Fatal("an empty comment is nothing said")
	}
	withNames, wrote, _ := Merge(nil, turned(ada))
	emptied, _, _ := Merge(withNames, Names{Wrote: wrote.Faces})
	if Bare(withNames) || !Bare(emptied) {
		t.Fatalf("with names %v, emptied %v:\n%s", Bare(withNames), Bare(emptied), emptied)
	}
	for name, b := range map[string]string{
		"another tool's":  strings.Replace(NewSidecar, `x:xmptk="Archivis"`, `x:xmptk="Adobe XMP Core 7.0"`, 1),
		"no toolkit":      strings.Replace(NewSidecar, ` x:xmptk="Archivis"`, ``, 1),
		"a property":      strings.Replace(NewSidecar, `rdf:about=""`, `rdf:about="" xmlns:xmp="http://ns.adobe.com/xap/1.0/" xmp:Rating="3"`, 1),
		"an element":      strings.Replace(NewSidecar, `<rdf:Description rdf:about=""/>`, `<rdf:Description rdf:about=""><x:y>1</x:y></rdf:Description>`, 1),
		"not XML":         "<oops",
		"no RDF":          `<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="Archivis"/>`,
		"another element": strings.Replace(NewSidecar, `<rdf:Description rdf:about=""/>`, `<rdf:Seq/>`, 1),
		// what a person or another tool added, though no XMP property
		"a comment":                  strings.Replace(NewSidecar, `<rdf:Description rdf:about=""/>`, `<!-- shot for the Tribune --><rdf:Description rdf:about=""/>`, 1),
		"a comment outside":          NewSidecar + "<!-- kept -->\n",
		"an instruction":             strings.Replace(NewSidecar, "<x:xmpmeta", "<?tool note?>\n<x:xmpmeta", 1),
		"an attribute on xmpmeta":    strings.Replace(NewSidecar, `x:xmptk="Archivis"`, `x:xmptk="Archivis" x:note="kept"`, 1),
		"an attribute on RDF":        strings.Replace(NewSidecar, `<rdf:RDF `, `<rdf:RDF xmlns:z="urn:z" z:note="kept" `, 1),
		"text in RDF":                strings.Replace(NewSidecar, `<rdf:Description rdf:about=""/>`, `kept<rdf:Description rdf:about=""/>`, 1),
		"an element in the meta":     strings.Replace(NewSidecar, " </rdf:RDF>\n", " </rdf:RDF>\n <z:note xmlns:z=\"urn:z\"/>\n", 1),
		"an element beside the meta": strings.Replace(NewSidecar, "<?xpacket end", "<z:note xmlns:z=\"urn:z\">kept</z:note>\n<?xpacket end", 1),
	} {
		if Bare([]byte(b)) {
			t.Errorf("%s: bare", name)
		}
	}
}

// A sidecar holding only Archivis's names is not where anything the file
// says came from.
func TestReadSkipsArchivisOnlySidecar(t *testing.T) {
	dir := t.TempDir()
	photo := dir + "/a.jpg"
	os.WriteFile(photo, jpegWith(darktable, nil), 0o644)
	side, _, _ := Merge(nil, turned(ada))
	os.WriteFile(photo+".xmp", side, 0o644)
	m, s, err := Read(photo)
	if err != nil || s != photo+".xmp" || !reflect.DeepEqual(m.Sources, []string{"embedded XMP"}) || len(m.People) != 0 {
		t.Fatalf("%+v %q %v", m, s, err)
	}
}

// A JPEG shot beside a raw file shares the raw file's sidecar (NAME.xmp,
// as Lightroom keeps it). Once Archivis writes the JPEG's own names into
// its own sidecar (NAME.JPG.xmp), the shared one is still read under it;
// where the photo's own sidecar says something, it wins.
func TestReadRawJPEGPair(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "IMG_0001.JPG")
	os.WriteFile(filepath.Join(dir, "IMG_0001.CR2"), []byte("raw"), 0o644)
	os.WriteFile(jpg, jpegWith("", nil), 0o644)
	shared := filepath.Join(dir, "IMG_0001.xmp")
	os.WriteFile(shared, []byte(lightroom), 0o644)
	m, _, err := Read(jpg)
	if err != nil || m.Title != "Place de la République" {
		t.Fatalf("before: %+v %v", m, err)
	}
	own, _, _ := Merge(nil, turned(ada))
	os.WriteFile(jpg+".xmp", own, 0o644)
	m, _, err = Read(jpg)
	if err != nil || m.Title != "Place de la République" || !reflect.DeepEqual(m.Keywords, []string{"protest", "Paris"}) ||
		!reflect.DeepEqual(m.Sources, []string{"IMG_0001.xmp"}) {
		t.Fatalf("with Archivis's names in its own sidecar: %+v %v", m, err)
	}
	// its own sidecar from another tool: its fields over the shared ones
	os.WriteFile(jpg+".xmp", []byte(darktable), 0o644)
	m, _, _ = Read(jpg)
	if m.Title != "Place de la République" || *m.Rating != -1 || !reflect.DeepEqual(m.Keywords, []string{"night"}) ||
		!reflect.DeepEqual(m.Sources, []string{"IMG_0001.xmp", "IMG_0001.JPG.xmp"}) {
		t.Fatalf("both: %+v", m)
	}
	fs, _ := SidecarFiles(jpg)
	if len(fs) != 2 || fs[0].Path != shared || fs[1].Path != jpg+".xmp" {
		t.Fatalf("sidecar files: %+v", fs)
	}
	sig := Signature(fs)
	os.WriteFile(shared, []byte(strings.Replace(lightroom, "République", "Republique", 1)), 0o644)
	if now, _ := SidecarFiles(jpg); Signature(now) == sig {
		t.Fatal("the shared sidecar changed and the signature did not")
	}
	// a photo with no extension has one name for both: read once
	bare := filepath.Join(dir, "scan")
	os.WriteFile(bare, jpegWith("", nil), 0o644)
	os.WriteFile(bare+".xmp", []byte(darktable), 0o644)
	if fs, _ := SidecarFiles(bare); len(fs) != 1 {
		t.Fatalf("no extension: %+v", fs)
	}
	if fs, _ := SidecarFiles(filepath.Join(dir, "none.jpg")); len(fs) != 0 || Signature(fs) != "" {
		t.Fatalf("none: %+v", fs)
	}
}

// The mark is Archivis's in either form: another tool that rewrites the
// sidecar can turn the Written field into an attribute (the reader takes
// both). A renamed person is then still written, and a remove still takes
// the region out.
func TestMergeKnowsItsMarkAsAnAttribute(t *testing.T) {
	out, wrote, err := Merge(nil, turned(ada))
	if err != nil {
		t.Fatal(err)
	}
	for name, form := range map[string]string{
		"on Extensions":    `<mwg-rs:Extensions archivis:Written="True"/>`,
		"on a Description": `<mwg-rs:Extensions><rdf:Description archivis:Written="True"/></mwg-rs:Extensions>`,
	} {
		from, to := strings.Index(string(out), "<mwg-rs:Extensions"), strings.Index(string(out), "</mwg-rs:Extensions>")
		if from < 0 || to < from {
			t.Fatalf("no Extensions in\n%s", out)
		}
		rewritten := string(out[:from]) + form + string(out[to+len("</mwg-rs:Extensions>"):])
		if strings.Contains(rewritten, "<archivis:Written>") {
			t.Fatalf("%s: not rewritten:\n%s", name, rewritten)
		}
		if m, err := ParsePacket([]byte(rewritten)); err != nil || len(m.People) != 0 {
			t.Fatalf("%s: the reader takes it for the file's: %+v %v", name, m, err)
		}
		lovelace := turned(Face{Name: "Ada Lovelace", Stored: ada.Stored, Shown: ada.Shown})
		lovelace.Wrote = wrote.Faces
		renamed, w, err := Merge([]byte(rewritten), lovelace)
		if err != nil || !reflect.DeepEqual(w.Faces, []string{"Ada Lovelace"}) || len(w.Kept) != 0 {
			t.Fatalf("%s: renamed: %+v %v", name, w, err)
		}
		if rs := allRegions(t, renamed); len(rs) != 1 || rs[0].name != "Ada Lovelace" {
			t.Fatalf("%s: renamed: %+v\n%s", name, rs, renamed)
		}
		gone, _, err := Merge([]byte(rewritten), Names{Wrote: wrote.Faces})
		if err != nil || len(allRegions(t, gone)) != 0 || strings.Contains(string(gone), "Regions") {
			t.Fatalf("%s: a remove left the region: %v\n%s", name, err, gone)
		}
	}
}

// The mark alone does not make a region Archivis's to take out: its name
// must be one Archivis recorded writing for the photo, or be written now. A
// marked region whose name was corrected in another tool (Ada to Ada
// Lovelace) is the file's own from then on: it is kept, without the mark,
// by a remove and by the next write.
func TestMergeKeepsAMarkedRegionRenamedElsewhere(t *testing.T) {
	out, w, err := Merge(nil, turned(ada))
	if err != nil {
		t.Fatal(err)
	}
	wrote := w.Faces
	corrected := strings.Replace(string(out), "<mwg-rs:Name>Ada</mwg-rs:Name>", "<mwg-rs:Name>Ada Lovelace</mwg-rs:Name>", 1)
	theirs := func(t *testing.T, b []byte) {
		t.Helper()
		rs := allRegions(t, b)
		if len(rs) != 1 || rs[0].name != "Ada Lovelace" || rs[0].ours || !sameBox(rs[0].area, ada.Stored) {
			t.Fatalf("the corrected region: %+v\n%s", rs, b)
		}
		if strings.Contains(string(b), "Written") || strings.Contains(string(b), "Extensions") {
			t.Fatalf("still marked as Archivis's:\n%s", b)
		}
		if m, err := ParsePacket(b); err != nil || len(m.People) != 1 || m.People[0].Name != "Ada Lovelace" {
			t.Fatalf("not read as the file's own: %+v %v", m, err)
		}
	}
	gone, w, err := Merge([]byte(corrected), Names{Wrote: wrote})
	if err != nil || len(w.Faces) != 0 {
		t.Fatal(w, err)
	}
	theirs(t, gone)
	if s, a := allKeywords(t, gone); len(s) != 0 || len(a) != 0 {
		t.Fatalf("the keyword Archivis added stayed: %q %q", s, a)
	}
	// the mark written back as an attribute goes the same way
	from, to := strings.Index(corrected, "<mwg-rs:Extensions"), strings.Index(corrected, "</mwg-rs:Extensions>")
	attr := corrected[:from] + `<mwg-rs:Extensions><rdf:Description archivis:Written="True"/></mwg-rs:Extensions>` + corrected[to+len("</mwg-rs:Extensions>"):]
	if gone, _, err := Merge([]byte(attr), Names{Wrote: wrote}); err != nil {
		t.Fatal(err)
	} else {
		theirs(t, gone)
	}
	// the next write: the file names that face now, and its name stands
	n := turned(ada, bob)
	n.Wrote = wrote
	next, w, err := Merge([]byte(corrected), n)
	if err != nil || !reflect.DeepEqual(w.Faces, []string{"Bob"}) || !reflect.DeepEqual(w.Kept, []string{"Ada"}) {
		t.Fatal(w, err)
	}
	rs := allRegions(t, next)
	if len(rs) != 2 || rs[0].name != "Ada Lovelace" || rs[0].ours || rs[1].name != "Bob" || !rs[1].ours {
		t.Fatalf("%+v\n%s", rs, next)
	}
	// one whose name Archivis recorded is its own still: renamed in
	// Archivis, it is replaced
	lovelace := turned(Face{Name: "Ada Lovelace", Stored: ada.Stored, Shown: ada.Shown})
	lovelace.Wrote = wrote
	renamed, w, err := Merge(out, lovelace)
	if rs := allRegions(t, renamed); err != nil || len(rs) != 1 || rs[0].name != "Ada Lovelace" || !rs[0].ours || len(w.Kept) != 0 {
		t.Fatalf("%+v %+v %v", rs, w, err)
	}
	// as is one whose name is written now, whatever is recorded (a
	// catalogue made anew)
	if again, _, err := Merge(out, turned(ada)); err != nil || string(again) != string(out) {
		t.Fatalf("written now, not recorded: %v\n%s", err, again)
	}
}

// One photo's names are taken out of a sidecar that another photo wrote its
// names into too (Names.Shared): the other's regions and keywords stay,
// mark and all, and are not taken for the file's own.
func TestMergeTakesOnePhotosNamesOutOfASharedSidecar(t *testing.T) {
	out, _, err := Merge(nil, turned(ada, bob))
	if err != nil {
		t.Fatal(err)
	}
	one, _, err := Merge(out, Names{Wrote: []string{"Ada"}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if rs := allRegions(t, one); len(rs) != 1 || rs[0].name != "Bob" || !rs[0].ours || !sameBox(rs[0].area, bob.Stored) {
		t.Fatalf("%+v\n%s", rs, one)
	}
	if s, a := allKeywords(t, one); !reflect.DeepEqual(s, []string{"Bob"}) || !reflect.DeepEqual(a, []string{"Bob"}) {
		t.Fatalf("keywords %q, added %q", s, a)
	}
	if m, err := ParsePacket(one); err != nil || !m.Empty() {
		t.Fatalf("the other photo's read as the file's own: %+v %v", m, err)
	}
	// a name not there to take: nothing changes
	if same, _, err := Merge(one, Names{Wrote: []string{"Ada"}, Shared: true}); err != nil || string(same) != string(one) {
		t.Fatalf("changed: %v\n%s", err, same)
	}
	// a keyword Archivis added under another photo's name stays, also
	// where that photo's region is no longer there
	from, to := strings.Index(string(out), "<rdf:li rdf:parseType=\"Resource\">"), strings.Index(string(out), "</rdf:li>")
	noAda := string(out[:from]) + string(out[to+len("</rdf:li>"):]) // Ada's region gone, her keyword still there
	if rs := allRegions(t, []byte(noAda)); len(rs) != 1 || rs[0].name != "Bob" {
		t.Fatalf("%+v", rs)
	}
	kept, _, err := Merge([]byte(noAda), Names{Wrote: []string{"Bob"}, Shared: true})
	if s, a := allKeywords(t, kept); err != nil || !reflect.DeepEqual(s, []string{"Ada"}) || !reflect.DeepEqual(a, []string{"Ada"}) {
		t.Fatalf("keywords %q, added %q %v\n%s", s, a, err, kept)
	}
	none, _, err := Merge(one, Names{Wrote: []string{"Bob"}, Shared: true})
	if err != nil || !Bare(none) {
		t.Fatalf("the last one taken out, it is not bare: %v\n%s", err, none)
	}
	// without Shared, a marked region under another name is the file's own
	if own, _, _ := Merge(out, Names{Wrote: []string{"Ada"}}); len(allRegions(t, own)) != 1 || allRegions(t, own)[0].ours {
		t.Fatalf("%s", own)
	}
}

// withTheirs is a sidecar Archivis made (so that Bare tells whether what
// someone put into it since would go with the file) whose Description holds
// inner, with the namespaces the fixtures below use declared.
func withTheirs(inner string) string {
	return strings.Replace(NewSidecar, `<rdf:Description rdf:about=""/>`,
		`<rdf:Description rdf:about="" xmlns:acme="urn:acme" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:mwg-rs="`+nsMWGRS+`" xmlns:stDim="`+nsStDim+`">`+inner+`</rdf:Description>`, 1)
}

// inAndOut writes Ada into a sidecar and takes her out again. Each step
// done a second time changes nothing. It returns the sidecar with her in it
// and with her taken out, and whether all that went as it should.
func inAndOut(t *testing.T, name, side string) (in, out []byte, ok bool) {
	t.Helper()
	in, w, err := Merge([]byte(side), turned(ada))
	if err != nil || !reflect.DeepEqual(w.Faces, []string{"Ada"}) || !reflect.DeepEqual(w.Keywords, []string{"Ada"}) {
		t.Errorf("%s: written: %+v %v\n%s", name, w, err, in)
		return nil, nil, false
	}
	if faces, keywords, err := Ours(in); err != nil || !reflect.DeepEqual(faces, []string{"Ada"}) || !reflect.DeepEqual(keywords, faces) {
		t.Errorf("%s: written: Archivis's are %q and %q %v\n%s", name, faces, keywords, err, in)
		return nil, nil, false
	}
	if again, _, err := Merge(in, turned(ada)); err != nil || string(again) != string(in) {
		t.Errorf("%s: written again, it changed: %v\n%s\n---\n%s", name, err, in, again)
		return nil, nil, false
	}
	out, left, err := Merge(in, Names{Wrote: w.Faces})
	if faces, keywords, _ := Ours(out); err != nil || len(left.Faces)+len(left.Keywords)+len(faces)+len(keywords) != 0 ||
		strings.Contains(string(out), "Ada") || strings.Contains(string(out), "archivis") {
		t.Errorf("%s: taken out: %+v %v\n%s", name, left, err, out)
		return nil, nil, false
	}
	if again, _, err := Merge(out, Names{Wrote: w.Faces}); err != nil || string(again) != string(out) {
		t.Errorf("%s: taken out again, it changed: %v\n%s\n---\n%s", name, err, out, again)
		return nil, nil, false
	}
	return in, out, true
}

// keptThroughout reports whether a sidecar holds each of want while Ada is
// written into it, after she is taken out (when Archivis has nothing left
// in it, and it is still not a sidecar to delete), and when she is written
// into it once more.
func keptThroughout(t *testing.T, name, side string, want ...string) {
	t.Helper()
	in, out, ok := inAndOut(t, name, side)
	if !ok {
		return
	}
	back, _, err := Merge(out, turned(ada))
	if err != nil {
		t.Errorf("%s: written once more: %v", name, err)
		return
	}
	if again, _, err := Merge(back, turned(ada)); err != nil || string(again) != string(back) {
		t.Errorf("%s: written once more and again, it changed: %v\n%s\n---\n%s", name, err, back, again)
	}
	for _, step := range []struct {
		when string
		b    []byte
	}{{"with Ada written", in}, {"with Ada taken out", out}, {"with Ada written once more", back}} {
		for _, w := range want {
			if !strings.Contains(string(step.b), w) {
				t.Errorf("%s: %s, lost %s:\n%s", name, step.when, w, step.b)
			}
		}
	}
	if Bare(out) {
		t.Errorf("%s: with Ada taken out, the sidecar counts as holding nothing, and would be deleted:\n%s", name, out)
	}
}

// goneWithTheNames reports whether a container that held nothing but what
// Archivis wrote went with Ada, leaving the sidecar one to delete.
func goneWithTheNames(t *testing.T, name, side, container string) {
	t.Helper()
	_, out, ok := inAndOut(t, name, side)
	if !ok {
		return
	}
	if strings.Contains(string(out), container) || !Bare(out) {
		t.Errorf("%s: %s left, or the sidecar not bare (%v):\n%s", name, container, Bare(out), out)
	}
}

// Taking Archivis's last region out leaves what else the regions hold: a
// comment, another tool's attribute or its element, in the Regions, in the
// list or in its bag. Only Archivis's own entries go.
func TestMergeKeepsWhatElseTheRegionsHold(t *testing.T) {
	for name, c := range map[string]struct{ regions, kept string }{
		"a comment in the Regions":     {`<mwg-rs:Regions rdf:parseType="Resource"><!-- drawn at the desk --><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`, `<!-- drawn at the desk -->`},
		"an attribute on the Regions":  {`<mwg-rs:Regions rdf:parseType="Resource" acme:tool="7"><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`, `acme:tool="7"`},
		"an element in the Regions":    {`<mwg-rs:Regions rdf:parseType="Resource"><acme:Note>kept</acme:Note><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`, `<acme:Note>kept</acme:Note>`},
		"an element in a Description":  {`<mwg-rs:Regions><rdf:Description><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList><acme:Note>kept</acme:Note></rdf:Description></mwg-rs:Regions>`, `<acme:Note>kept</acme:Note>`},
		"a comment in the list":        {`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:RegionList><!-- none yet --><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`, `<!-- none yet -->`},
		"an attribute on the list":     {`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:RegionList acme:order="left to right"><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`, `acme:order="left to right"`},
		"an element in the list":       {`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:RegionList><rdf:Bag/><acme:Note>kept</acme:Note></mwg-rs:RegionList></mwg-rs:Regions>`, `<acme:Note>kept</acme:Note>`},
		"a comment in the bag":         {`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:RegionList><rdf:Bag><!-- none yet --></rdf:Bag></mwg-rs:RegionList></mwg-rs:Regions>`, `<!-- none yet -->`},
		"an attribute on the bag":      {`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:RegionList><rdf:Bag acme:order="left to right"/></mwg-rs:RegionList></mwg-rs:Regions>`, `acme:order="left to right"`},
		"an element in the bag":        {`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:RegionList><rdf:Bag><acme:Note>kept</acme:Note></rdf:Bag></mwg-rs:RegionList></mwg-rs:Regions>`, `<acme:Note>kept</acme:Note>`},
		"text in the Regions":          {`<mwg-rs:Regions rdf:parseType="Resource">drawn at the desk<mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`, `drawn at the desk`},
		"a comment in the dimensions":  {`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:AppliedToDimensions stDim:w="4000" stDim:h="3000" stDim:unit="pixel"><!-- of the scan --></mwg-rs:AppliedToDimensions><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`, `<!-- of the scan -->`},
		"an attribute on a dimension":  {`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:AppliedToDimensions rdf:parseType="Resource"><stDim:w acme:from="scan">4000</stDim:w><stDim:h>3000</stDim:h><stDim:unit>pixel</stDim:unit></mwg-rs:AppliedToDimensions><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`, `acme:from="scan"`},
		"another field of the Regions": {`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList><mwg-rs:Checked>2024</mwg-rs:Checked></mwg-rs:Regions>`, `<mwg-rs:Checked>2024</mwg-rs:Checked>`},
	} {
		keptThroughout(t, name, withTheirs(c.regions), c.kept)
	}
	// a note someone put into the regions Archivis itself wrote
	own, _, err := Merge(nil, turned(ada))
	if err != nil {
		t.Fatal(err)
	}
	noted := strings.Replace(string(own), "<mwg-rs:RegionList>", "<!-- checked by Jo --><mwg-rs:RegionList>", 1)
	out, _, err := Merge([]byte(noted), Names{Wrote: []string{"Ada"}})
	if err != nil || len(allRegions(t, out)) != 0 || !strings.Contains(string(out), "<!-- checked by Jo -->") || Bare(out) {
		t.Errorf("a note in Archivis's own regions: bare %v, %v\n%s", Bare(out), err, out)
	}
}

// Regions that hold nothing but what Archivis writes around its own (the
// list, empty, and the plain dimensions), however another tool laid them
// out since, go with its last region.
func TestMergeRemovesRegionsThatHoldNothingElse(t *testing.T) {
	for name, regions := range map[string]string{
		"an empty list":                    `<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`,
		"no list":                          `<mwg-rs:Regions rdf:parseType="Resource"/>`,
		"whitespace and an empty comment":  "<mwg-rs:Regions rdf:parseType=\"Resource\">\n <!-- -->\n <mwg-rs:RegionList>\n  <rdf:Seq>\n  </rdf:Seq>\n </mwg-rs:RegionList>\n</mwg-rs:Regions>",
		"dimensions as attributes":         `<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:AppliedToDimensions stDim:w="4000" stDim:h="3000" stDim:unit="pixel"/><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`,
		"dimensions as elements":           `<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:AppliedToDimensions rdf:parseType="Resource"><stDim:w>4000</stDim:w><stDim:h>3000</stDim:h><stDim:unit>pixel</stDim:unit></mwg-rs:AppliedToDimensions><mwg-rs:RegionList><rdf:Bag></rdf:Bag></mwg-rs:RegionList></mwg-rs:Regions>`,
		"all in Descriptions":              `<mwg-rs:Regions><rdf:Description><mwg-rs:AppliedToDimensions><rdf:Description stDim:w="4000" stDim:h="3000" stDim:unit="pixel"/></mwg-rs:AppliedToDimensions><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></rdf:Description></mwg-rs:Regions>`,
		"a declaration nothing else needs": `<mwg-rs:Regions rdf:parseType="Resource" xmlns:other="urn:other"><mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList></mwg-rs:Regions>`,
	} {
		goneWithTheNames(t, name, withTheirs(regions), "Regions")
	}
}

// Dimensions already there are brought up to the photo's where they are
// written, as attributes or as elements. What else that element holds
// (another tool's attribute, a comment, an element) is kept as it is.
func TestMergeKeepsWhatElseTheDimensionsHold(t *testing.T) {
	list := `<mwg-rs:RegionList><rdf:Bag/></mwg-rs:RegionList>`
	for name, c := range map[string]struct{ dims, want string }{
		"as attributes": {
			`<mwg-rs:AppliedToDimensions stDim:w="100" stDim:h="50" stDim:unit="inch" acme:from="scan"><!-- measured by hand --><acme:Note>kept</acme:Note></mwg-rs:AppliedToDimensions>`,
			`<mwg-rs:AppliedToDimensions stDim:w="4000" stDim:h="3000" stDim:unit="pixel" acme:from="scan"><!-- measured by hand --><acme:Note>kept</acme:Note></mwg-rs:AppliedToDimensions>`},
		"as elements": {
			`<mwg-rs:AppliedToDimensions rdf:parseType="Resource" acme:from="scan"><!-- measured by hand --><stDim:w>100</stDim:w><stDim:h>50</stDim:h><stDim:unit>inch</stDim:unit><acme:Note>kept</acme:Note></mwg-rs:AppliedToDimensions>`,
			`<mwg-rs:AppliedToDimensions rdf:parseType="Resource" acme:from="scan"><!-- measured by hand --><stDim:w>4000</stDim:w><stDim:h>3000</stDim:h><stDim:unit>pixel</stDim:unit><acme:Note>kept</acme:Note></mwg-rs:AppliedToDimensions>`},
		"in a Description": {
			`<mwg-rs:AppliedToDimensions acme:from="scan"><!-- measured by hand --><rdf:Description stDim:w="100" stDim:h="50" stDim:unit="pixel" acme:by="Jo"><!-- twice --></rdf:Description></mwg-rs:AppliedToDimensions>`,
			`<mwg-rs:AppliedToDimensions acme:from="scan"><!-- measured by hand --><rdf:Description stDim:w="4000" stDim:h="3000" stDim:unit="pixel" acme:by="Jo"><!-- twice --></rdf:Description></mwg-rs:AppliedToDimensions>`},
		"an element with a comment in it": {
			`<mwg-rs:AppliedToDimensions rdf:parseType="Resource"><stDim:w><!-- wide -->100</stDim:w><stDim:h>50</stDim:h><stDim:unit>pixel</stDim:unit></mwg-rs:AppliedToDimensions>`,
			`<mwg-rs:AppliedToDimensions rdf:parseType="Resource"><stDim:w><!-- wide -->4000</stDim:w><stDim:h>3000</stDim:h><stDim:unit>pixel</stDim:unit></mwg-rs:AppliedToDimensions>`},
		"one of them missing": {
			`<mwg-rs:AppliedToDimensions acme:from="scan" stDim:w="100" stDim:h="50"/>`,
			`<mwg-rs:AppliedToDimensions acme:from="scan" stDim:w="4000" stDim:h="3000" stDim:unit="pixel"/>`},
	} {
		side := withTheirs(`<mwg-rs:Regions rdf:parseType="Resource">` + c.dims + list + `</mwg-rs:Regions>`)
		keptThroughout(t, name, side, c.want)
		// read as the photo's by whoever reads the sidecar next
		if in, _, err := Merge([]byte(side), turned(ada)); err == nil {
			doc, _ := parseDoc(in)
			if wd, ht := dims(doc.find(func(e *xel) bool { return e.is(nsMWGRS, "AppliedToDimensions") })); wd != 4000 || ht != 3000 {
				t.Errorf("%s: read back as %d by %d:\n%s", name, wd, ht, in)
			}
		}
	}
	// dimensions that are the photo's already are not touched at all
	same := withTheirs(`<mwg-rs:Regions rdf:parseType="Resource"><mwg-rs:AppliedToDimensions rdf:parseType="Resource"><stDim:h> 3000 </stDim:h><stDim:w>4000</stDim:w><stDim:unit>pixel</stDim:unit></mwg-rs:AppliedToDimensions>` + list + `</mwg-rs:Regions>`)
	if in, _, err := Merge([]byte(same), turned(ada)); err != nil || !strings.Contains(string(in), `<stDim:h> 3000 </stDim:h><stDim:w>4000</stDim:w><stDim:unit>pixel</stDim:unit>`) {
		t.Errorf("the photo's own dimensions rewritten: %v\n%s", err, in)
	}
}

// Taking Archivis's last keyword out leaves what else the keywords property
// holds: a comment, another tool's attribute or its element, in the
// property or in its list.
func TestMergeKeepsWhatElseTheKeywordsHold(t *testing.T) {
	for name, c := range map[string]struct{ subject, kept string }{
		"a comment in the property":    {`<dc:subject><!-- from the picture desk --><rdf:Bag/></dc:subject>`, `<!-- from the picture desk -->`},
		"an attribute on the property": {`<dc:subject acme:source="desk"><rdf:Bag/></dc:subject>`, `acme:source="desk"`},
		"an element in the property":   {`<dc:subject><rdf:Bag/><acme:Note>kept</acme:Note></dc:subject>`, `<acme:Note>kept</acme:Note>`},
		"a comment in the list":        {`<dc:subject><rdf:Bag><!-- none yet --></rdf:Bag></dc:subject>`, `<!-- none yet -->`},
		"an attribute on the list":     {`<dc:subject><rdf:Bag acme:order="as given"/></dc:subject>`, `acme:order="as given"`},
		"an element in the list":       {`<dc:subject><rdf:Seq><acme:Note>kept</acme:Note></rdf:Seq></dc:subject>`, `<acme:Note>kept</acme:Note>`},
		"a language on the property":   {`<dc:subject xml:lang="en"><rdf:Bag/></dc:subject>`, `<dc:subject xml:lang="en">`},
	} {
		keptThroughout(t, name, withTheirs(c.subject), c.kept)
	}
	// a note someone put into the keywords Archivis itself wrote
	own, _, err := Merge(nil, turned(ada))
	if err != nil {
		t.Fatal(err)
	}
	noted := strings.Replace(string(own), "<dc:subject>", "<dc:subject><!-- checked by Jo -->", 1)
	out, _, err := Merge([]byte(noted), Names{Wrote: []string{"Ada"}})
	if s, _ := allKeywords(t, out); err != nil || len(s) != 0 || !strings.Contains(string(out), "<!-- checked by Jo -->") || Bare(out) {
		t.Errorf("a note in Archivis's own keywords: bare %v, %v\n%s", Bare(out), err, out)
	}
}

// A keywords property that holds nothing else goes with Archivis's last
// keyword.
func TestMergeRemovesKeywordsThatHoldNothingElse(t *testing.T) {
	for name, subject := range map[string]string{
		"an empty list":                    `<dc:subject><rdf:Bag/></dc:subject>`,
		"an empty sequence":                `<dc:subject><rdf:Seq></rdf:Seq></dc:subject>`,
		"whitespace and an empty comment":  "<dc:subject>\n <!-- -->\n <rdf:Bag>\n </rdf:Bag>\n</dc:subject>",
		"a declaration nothing else needs": `<dc:subject xmlns:other="urn:other"><rdf:Bag/></dc:subject>`,
	} {
		goneWithTheNames(t, name, withTheirs(subject), "dc:subject")
	}
}

// A sidecar is one XML document. A second element after the packet, or
// words outside it, make it no XML: it is not written into, since it would
// be written back as broken as it was. Space, comments, the xpacket wrapper
// and a byte order mark around the element are as they should be.
func TestMergeRefusesWhatIsOutsideTheDocument(t *testing.T) {
	const packet = `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description rdf:about=""/></rdf:RDF></x:xmpmeta>`
	for name, b := range map[string]string{
		"a second element":  packet + "\n<junk/>",
		"a second packet":   packet + "\n" + packet,
		"an element before": "<junk/>\n" + packet,
		"words after":       packet + "\ntrailing words",
		"words before":      "leading words\n" + packet,
	} {
		if _, _, err := Merge([]byte(b), turned(ada)); err == nil {
			t.Errorf("%s: written", name)
		}
		if Check([]byte(b)) == nil {
			t.Errorf("%s: passes for a sidecar that can be written into", name)
		}
	}
	for name, b := range map[string]string{
		"space and a comment": "\n <!-- by hand -->\n" + packet + "\n\n",
		"the xpacket wrapper": `<?xpacket begin="` + "\ufeff" + `" id="W5M0MpCehiHzreSzNTczkc9d"?>` + "\n" + packet + "\n" + `<?xpacket end="w"?>` + "\n",
		"a byte order mark":   "\ufeff" + packet,
	} {
		out, _, err := Merge([]byte(b), turned(ada))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if rs := allRegions(t, out); len(rs) != 1 || rs[0].name != "Ada" {
			t.Errorf("%s: %+v\n%s", name, rs, out)
		}
	}
}

// A sidecar of more elements than a packet may have, or nested deeper, is
// not written into, as it is not read: walking it would take memory and
// time without end. One just within both is.
func TestMergeRefusesASidecarTooLargeToWalk(t *testing.T) {
	const (
		head = `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description rdf:about="">`
		tail = `</rdf:Description></rdf:RDF></x:xmpmeta>`
		own  = 3 // the elements of head
	)
	nested := func(n int) string { return head + strings.Repeat("<a>", n) + strings.Repeat("</a>", n) + tail }
	flat := func(n int) string { return head + strings.Repeat("<a/>", n) + tail }
	for name, b := range map[string]string{
		"nested too deep":   nested(maxDepth - own + 1),
		"too many elements": flat(maxNodes - own + 1),
	} {
		if _, _, err := Merge([]byte(b), turned(ada)); err == nil {
			t.Errorf("%s: written", name)
		}
		if Check([]byte(b)) == nil {
			t.Errorf("%s: passes for a sidecar that can be written into", name)
		}
	}
	for name, b := range map[string]string{
		"as deep as may be": nested(maxDepth - own),
		"as many as may be": flat(maxNodes - own),
	} {
		if _, _, err := Merge([]byte(b), turned(ada)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A keyword Archivis added, and another tool added again since, is in the
// keywords twice, and only one of the two is Archivis's: taking the name out
// takes one, and leaves the other tool's.
func TestMergeLeavesAKeywordAddedAgainElsewhere(t *testing.T) {
	out, w, err := Merge(nil, turned(ada, bob))
	if err != nil || !reflect.DeepEqual(w.Keywords, []string{"Ada", "Bob"}) {
		t.Fatal(w, err)
	}
	const theirs = `<rdf:li>Bob</rdf:li>
     <rdf:li>ada</rdf:li>`
	again := strings.Replace(string(out), "<rdf:li>Bob</rdf:li>", theirs, 1)
	if s, a := allKeywords(t, []byte(again)); !reflect.DeepEqual(s, []string{"Ada", "Bob", "ada"}) || !reflect.DeepEqual(a, []string{"Ada", "Bob"}) {
		t.Fatalf("the sidecar as the other tool left it: keywords %q, added %q", s, a)
	}
	// while the name is written, both stay, and one is still Archivis's
	next := turned(ada, bob)
	next.Wrote = w.Faces
	kept, w2, err := Merge([]byte(again), next)
	if s, a := allKeywords(t, kept); err != nil || !reflect.DeepEqual(s, []string{"Ada", "Bob", "ada"}) || !reflect.DeepEqual(a, []string{"Ada", "Bob"}) {
		t.Fatalf("still named: keywords %q, added %q (%v)", s, a, err)
	}
	// Ada's name taken off: one of the two goes
	next = turned(bob)
	next.Wrote = w2.Faces
	out, w3, err := Merge(kept, next)
	if s, a := allKeywords(t, out); err != nil || !reflect.DeepEqual(s, []string{"Bob", "ada"}) || !reflect.DeepEqual(a, []string{"Bob"}) || !reflect.DeepEqual(w3.Keywords, []string{"Bob"}) {
		t.Fatalf("Ada taken off: keywords %q, added %q, recorded %q (%v)", s, a, w3.Keywords, err)
	}
	// and what is left is the file's own: a later write leaves it
	out, _, err = Merge(out, Names{Wrote: w3.Faces})
	if s, a := allKeywords(t, out); err != nil || !reflect.DeepEqual(s, []string{"ada"}) || a != nil {
		t.Fatalf("all names taken off: keywords %q, added %q (%v)", s, a, err)
	}
}
