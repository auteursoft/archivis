# Archivis

Face search, natural-language search and objective quality ranking for very
large personal photo archives (built for a ~20 TB collection). One Go binary,
everything runs locally, nothing leaves your machine.

* **Find people.** Every face is detected (SCRFD) and embedded (ArcFace,
  InsightFace *buffalo_l*). Upload a photo to find everyone in it across the
  archive, click any face to see that person elsewhere, name people once and
  Archivis labels the rest of their photos automatically. *Discover* surfaces
  frequently-photographed people you haven't named yet.
* **Search by description.** "protest at night in the rain", "kids in snow",
  "press conference" — CLIP (ViT-B/32) text-to-image search, plus "more like
  this photo". Describe what is visible; ambiguous single words can mislead
  ("Bombay" finds the city, "a black Bombay cat" finds the cat).
* **Rank by objective quality.** Every photo gets separately measured focus
  (with face focus for portraits), exposure/clipping, colour cast / white
  balance, noise and JPEG compression — each checked against photos with known
  applied defects — plus a technical score calibrated on 10,000 photos rated by
  people, with Google Research's MUSIQ image-quality model blended in, and an aesthetic score fit to ~30 people's ratings of appeal per
  photo, which learns your own taste from ratings you give on photo pages.
  Aesthetic profiles keep more than one taste side by side (a
  photojournalist's and a picture editor's, say), each with its own score
  for every photo, its own trained model and its own choice in the Sort menu.
  Filter ("sharp, well exposed, neutral colour, no heavy
  compression"), see warning badges on thumbnails, and sort
  ("worst first" for culling). The form shows Sort alone, with the filters
  under Advanced; help beside Sort and the badges says what each means where
  it appears, and the *Scores* page in the UI explains each number.
* **Journalistic triage.** Bursts/sequences with the best frame first,
  duplicate detection (identical copies anywhere, and highly similar shots of
  one scene by visual similarity; also per album), zero-shot categories (protest, speech, sports, crowd,
  portrait, document/screenshot, …; editable), EXIF/camera/lens/date filters,
  export of picks as symlinks or copies (e.g. to import into Lightroom).
  Alike shots of one scene stack as one card, the best shot on top.
  Flag photos keep / slow storage / delete as you go; admins review the
  flags, and the server moves the files to the folders you name (nothing is
  erased, and a photo moved for deletion can be restored with the names,
  ratings, stars and places in sets it had).
  Albums browse the indexed folders, with every Apple Photos library together
  as one "iPhone" album. Memes and screenshots (no camera in the metadata,
  and they look like one) are left out of the pages unless asked for (the
  command line lists everything unless given `--source`). Each account stars the
  photos it likes and lists them under Starred, and puts photos from any
  folder together in sets, private or shared.
* **Reads what your files say about themselves.** Titles, captions,
  headlines, keywords, ratings, colour labels, places, creators and named
  faces written by Lightroom, Capture One, Photo Mechanic, digiKam or
  darktable (embedded XMP, IPTC, and `.xmp` sidecars) show on each photo's
  page, and the Words and Keyword filters find photos by them. A sidecar that
  changes is read again by the next index. Turned on, the names you give
  faces go into the photos' XMP sidecars, for other tools and whoever has
  the photos next (the photos themselves are never written).
* **Learns from several people, and shows what it learned.** With accounts,
  everyone can rate photos, viewers too, and each person's judgements are
  kept under their name. The *Models* page shows which models learn from
  feedback and how much they have, trains and changes the aesthetic blend
  from the browser, and lists feedback that pulls a model the wrong way: a
  face that may be misnamed, a rating far from everyone else's, a rater
  whose taste differs.
* **Looks after the archive.** `verify` reads photos again and compares
  each with the fingerprint taken when it was catalogued, so a file gone bad
  on a drive is found while a backup still has it, and the Copies filter
  lists photos with no other copy catalogued. The *Storage* page lists the
  folders indexed (the collections) and follows them when a drive is
  mounted elsewhere or copied to a bigger one, keeping everything people
  gave the photos.
* **Built for scale.** Parallel, incremental and resumable indexing (Ctrl-C any
  time, rerun to continue). Moved/renamed files and byte-identical copies are
  recognised by content fingerprint and not re-analysed. RAW files are read via
  their embedded full-size JPEG previews (CR2, CR3, NEF, ARW, DNG, RAF, ORF,
  RW2, PEF, …); HEIC via `sips` on macOS (or libheif/ImageMagick/libvips).
  `prune` keeps entries on drives that look offline: a folder whose
  catalogued files are all missing and that is itself gone or empty is held
  back unless you pass `--all-missing`. A removed photo's hand-given names,
  ratings, stars and places in sets move to an identical photo still catalogued, if any. `index --prune` prunes after each
  complete run, and only when every folder it indexes is there and not
  empty, before and after the run, and the run read and recorded
  everything; otherwise it logs why and prunes nothing (not with `--force`,
  which doesn't recognise moved photos).

Your photos are never altered. A file is moved only when it is flagged for
slow storage or for deletion, an admin has decided (where there are
accounts) and you have set where such photos go. With the sidecars setting
on, names are written into XMP sidecars beside the photos, never into the
photos.

## Install

Requires Go 1.24+ and a C compiler (Xcode command-line tools on macOS).
For a permanent setup on macOS or Ubuntu (background services, nightly
indexing, access from other devices, backups) follow **[DEPLOY.md](DEPLOY.md)**.

```sh
go build -o archivis ./cmd/archivis
sudo mkdir -p /usr/local/bin && sudo install -m 755 archivis /usr/local/bin/archivis   # on your PATH
archivis setup          # downloads ONNX Runtime + models (~900 MB) into ~/.archivis
```

(Without the install step, run it as `./archivis` from this folder instead.
Or skip the clone: `go install github.com/auteursoft/archivis/cmd/archivis@latest`
puts it in `$(go env GOPATH)/bin`.)

`setup` fetches ONNX Runtime 1.29 for your platform, and as ONNX models
InsightFace buffalo_l (face detection + recognition), OpenAI CLIP ViT-B/32
and Google Research's MUSIQ (image quality, for the technical score). The
aesthetic model is built in. Every download, including the ONNX Runtime
archive, is checked against a pinned SHA-256 before it is used. Data lives in
`~/.archivis` (override with `--data DIR` or `ARCHIVIS_DATA`).

Prebuilt ONNX Runtime archives exist for Apple Silicon Macs, Linux x64/arm64
and Windows x64. Microsoft no longer ships one for Intel Macs: there, install
ONNX Runtime 1.29 yourself (for example `brew install onnxruntime`) and run
`archivis setup --skip-runtime`. Archivis finds the library in
`/usr/local/lib` and `/opt/homebrew/lib`; anywhere else, pass
`--ort-lib /path/to/libonnxruntime.dylib`.

Note: the InsightFace models are released for **non-commercial research use
only**. That fits a personal archive; check the licence before any commercial
use.

## Use

```sh
# Index (repeat with more folders/drives any time; only new/changed files are processed)
archivis index /Volumes/Archive1 /Volumes/Archive2 --exclude "Lightroom Backups"
archivis index          # later: every collection indexed so far (also listed on the Storage page)

# Browse, search and name people in the web UI
archivis serve          # → http://127.0.0.1:8088

# Sharing it: an account for you, then invite others from the Users page
archivis users add-admin yourname
```

Accounts have three roles (viewer, editor, admin), single-use invitation
links and Argon2id password hashes; see [DEPLOY.md](DEPLOY.md#accounts).

From the terminal:

```sh
archivis search "firefighters at night" --min-focus 0.7
archivis search --face portrait-of-alice.jpg --format paths
archivis search --like reference.jpg --year 2019
archivis list --year-from 2015 --year-to 2018 --sort aesthetic --limit 50   # a range of years
archivis list --person "Alice Smith" --min-overall 70 --sort aesthetic --format csv > alice.csv
archivis list --sort worst --limit 500 --format paths        # culling candidates
archivis export --tag protest --min-focus 0.7 --min-exposure 0.8 --limit 300 ~/Desktop/protest-picks
archivis people list                                # everyone named so far
archivis people match                               # auto-label faces of named people
archivis people rename "Alice" "Alice Smith"
archivis people merge "Alice Smith" "A. Smith"      # fold the second into the first
archivis people delete "Unknown 3"                  # its faces become unlabelled
archivis aesthetic train   # learn your taste from ratings given in the web UI
archivis aesthetic train --profile photojournalism   # the same for one aesthetic profile (DEPLOY.md, Profiles)
archivis list --sort aesthetic:photojournalism --limit 50   # the photos by that profile's score
archivis aesthetic models  # every aesthetic model used, and the current blend
archivis models            # what learns from your feedback, and how to refine it (also the Models page)
archivis retag          # after editing ~/.archivis/categories.txt
archivis prune /Volumes/Archive1   # forget files deleted from that drive
archivis index --prune /Volumes/Archive1 /Volumes/Archive2   # index, then forget deleted files if both drives are there
archivis quality backfill   # MUSIQ-score photos indexed before it was installed (or nightly: index --backfill 2h)
archivis flags set-cold /Volumes/Cold/archivis   # where photos flagged "slow storage" go (set-delete: "delete")
archivis flags apply --dry-run   # what the flags would move (apply moves it; nightly: index --apply-flags)
archivis flags deleted           # photos moved to the delete location (flags restore ID brings one back)
archivis verify --for 2h         # read photos again: has any gone bad on disk? (verify status; nightly: index --verify 30m)
archivis roots                   # the collections: the folders indexed (roots relocate OLD NEW when a drive moves; also the Storage page)
archivis sets                    # sets of photos put together by hand (export --set "Book picks" --limit 0 --copy DIR)
archivis groups                  # are bursts, stacks, duplicates and albums up to date? (groups rebuild)
archivis list --keyword protest --words "paris march"   # keywords and words the files carry
archivis meta backfill --for 2h   # read them for photos catalogued before (meta show FILE: one file)
archivis settings set sidecars on   # write the names given here into XMP sidecars (archivis sidecars)
archivis stats ; archivis errors
archivis inspect --previews ~/Desktop/check /Volumes/Card/DCIM   # what Archivis reads from your camera's files
archivis version        # which build is installed, to check an update took
```

## Performance and hardware

Measured on one CPU core for a 24 MP JPEG with 6 faces: decode 0.7 s, face
detection 0.3–0.5 s, ArcFace ≈0.33 s per face, CLIP 0.2 s, quality metrics
0.2 s. Indexing therefore runs at roughly **0.5 photos/s per core**, so
expect 4–6 photos/s on an 8–10 core machine. That is several days for a few
million photos: let it run overnight, interrupt freely, it resumes.

* `--provider auto` uses CoreML on macOS (Neural Engine, GPU and CPU) and the
  CPU elsewhere; `--provider coreml-gpu` keeps CoreML off the Neural Engine
  (GPU and CPU only); `--provider cuda` with `archivis setup --cuda` uses an
  NVIDIA GPU (CUDA 12 build; Linux and Windows x64).
  If an accelerator gives trouble, `--provider cpu` always works.
  `--clip-provider` and `--face-provider` put CLIP or the face models alone
  on another provider (each where it is fastest; see DEPLOY.md, "Comparing
  the Neural Engine, GPU and CPU").
* Network drives: run the indexer on the machine with the disks if you can;
  JPEG decoding needs the whole file.
* Searching is brute-force and exact: about 0.12 s per million faces on 4
  cores. On a 1-million-photo test catalogue, browsing and filtering take
  0.06–0.4 s, text and face search 0.15–0.25 s (0.4–1 s for text search
  combined with filters such as a person, year or tag).
* The web UI keeps every embedding in memory: about 1.1 GB RAM per million
  photos + faces on top of 1.4 GB for the models (≈10 GB for 3M photos with 5M
  faces), and takes about 25 s per million to start. Indexing does not.
* Catalogue size: roughly 2 KB per photo plus 1 KB per face in SQLite, and
  ~40 KB of thumbnails per photo.

## How it works

```
cmd/archivis          CLI (setup, index, serve, search, list, export, people, …)
internal/imageio      decoding, EXIF, RAW preview extraction, orientation, resampling, pHash
internal/quality      focus / exposure / colour cast / noise / colourfulness metrics, technical rating models
internal/ml           ONNX Runtime: SCRFD, ArcFace (+alignment), CLIP (+BPE tokenizer), MUSIQ, aesthetic head and its fitting
internal/xmp          what files say about themselves: reading XMP, IPTC and sidecars; writing names into sidecars
internal/indexer      parallel incremental pipeline, thumbnails, zero-shot categories; aesthetic training and
                      profiles, fixity checks, flag moves and restores, sidecar writing, collections
internal/store        SQLite catalogue (photos, faces, people, tags; accounts, stars, flags, sets, settings,
                      groups, file metadata, aesthetic feedback and profiles, fixity)
internal/vindex       in-memory int8 vector index (cosine, multi-query)
internal/catalog      search, person auto-matching, people discovery, faces that may be misnamed
internal/auth         password hashing (Argon2id), sign-in and invitation tokens, limits on failed sign-ins
internal/web          local web UI (Go templates, no build step)
```

## How well it works

See **[VALIDATION.md](VALIDATION.md)**: every component measured against ground
truth (identity labels, human-drawn face boxes, human quality ratings, known
applied defects, class labels), with the defects those tests uncovered and how
they were fixed. Headlines: 99.65% on the LFW face-verification benchmark;
99.9% precision / 98.9% recall when naming people from a single confirmed
face among 5,400 strangers; a scripted "label every photo of this person" task
completed 10/10 times in 3.0 actions; technical score agrees with human
ratings at Spearman 0.77 on held-out photos with MUSIQ (0.63 without); training on 20 of a person's
own ratings cuts the aesthetic score's error for that person by a fifth. Rerun everything with
`tools/validate/`.

Tests: `go test ./...`. The model tests also need the downloaded models and
the ONNX Runtime library; without them they are skipped:

```sh
ARCHIVIS_TEST_MODELS=~/.archivis/models ONNXRUNTIME_LIB=~/.archivis/lib/libonnxruntime.dylib go test ./internal/ml/
```

Add `ARCHIVIS_REQUIRE_MODELS=1` to make a missing model or library a failure
instead of a skip (CI does). `ARCHIVIS_TEST_PROVIDER` runs them with another
provider (`coreml`, `coreml-gpu`, ...) against the same references, and
compares its outputs and speed with the CPU's (see DEPLOY.md, "Comparing
the Neural Engine, GPU and CPU").

The pages are also tested at work in real browsers, with a keyboard, a
mouse and (in Chrome's emulation of a phone) a finger. These tests are
behind a build tag, so `go test ./...` needs no browser. They drive the
browser through its own driver (chromedriver, geckodriver or safaridriver,
which must be installed with it; Safari wants `sudo safaridriver --enable`
once):

```sh
ARCHIVIS_BROWSER=safari go test -tags browser -run TestBrowser -v ./internal/web/
```

CI runs them in Chrome, Firefox and Safari. They cannot tell what a screen
reader says aloud, nor stand in for a phone's own browser.

The earlier Python prototype lives in the `legacy/` folder of
[auteursoft/DoFISaC](https://github.com/auteursoft/DoFISaC) for reference.
