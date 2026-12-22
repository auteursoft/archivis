# Archivis task list and critical path

Source: two pages of handwritten notes (20261221_5c.pdf) and your reply of December 21 on RAW, bursts and hover help.
Checked against: auteursoft/archivis, main at 2fea0f4 (merge of PR 40, December 13), the nine open pull requests at their heads, and every issue, pull request, comment and review thread on GitHub, read on December 21, 2026 at about 19:20 UTC.

Repo facts are verified in the code or on GitHub unless a line says "inferred". Sizes (S, M, L) are my estimates, not measurements. "On GitHub" lines say what already tracks a task there.

## Critical path

**1 → 16 → 17 → 19, with 18 running alongside from the start**

1. Land the open pull requests (task 1).
2. Model retraining from the page (task 16). It arrives with PR 44, so it is done when task 1 lands.
3. Aesthetic profiles (task 17).
4. Train, validate and sort by profile (task 19).

Photojournalism ratings (task 18) are still the long wait: a photojournalist has to rate about 100 photos before anything can be trained. The recheck moved it off the end of the chain. Ratings are already stored per rater on main, so collecting them does not have to wait for tasks 1, 16 or 17. Task 19 needs both 17 and 18.

Next longest chains: 1 → 23 → 24 → 25 (metadata scrub) and 1 → 2 → 5 (culling).
The notes call culling the most important thing, if I read that line right, so tasks 2 and 5 are worth starting as soon as task 1 lands even though they are not on the critical path. Main already has a "Worst first (cull)" sort, and PR 40 added flag keys on the photo page (k, s, d, and x to clear).

```mermaid
graph LR
  T1["1 Land pull requests"]:::cp --> T16["16 Retraining page"]:::cp
  T16 --> T17["17 Aesthetic profiles"]:::cp
  T17 --> T19["19 Train, validate, sort"]:::cp
  T18["18 Photojournalism ratings"]:::cp --> T19
  T13["13 Scores explained in place"] --> T19
  T1 --> T2["2 Photos per page"] --> T3["3 Page X of Y"]
  T2 --> T5["5 Select all on a page"]
  T1 --> T4["4 Thumbnail size"]
  T1 --> T6["6 RAW/JPEG indicator"] --> T7["7 RAW leads its stack"]
  T1 --> T26["26 Burst definition settings"] --> T8["8 Hover help"]
  T8 --> T9["9 2 of 4 frames"] --> T10["10 Cleaner album bursts"]
  T1 --> T11["11 Zoom"] --> T12["12 Compare two"]
  T1 --> T13 --> T14["14 Reason for a low rating"]
  T1 --> T15["15 Demote colour cast"]
  T1 --> T20["20 Fuzzy name search"]
  T1 --> T21["21 Undo bad tagging"]
  T1 --> T22["22 Unknown for people"]
  T1 --> T24["24 Scrub metadata"]
  T23["23 Scrub scope"] --> T24 --> T25["25 Scrub check"]
  classDef cp stroke-width:4px
```

## What the GitHub recheck changed (December 21, about 19:20 UTC)

GitHub now answers for this repository. The repository has 14 open issues (45 to 56, 62, 63), 9 open pull requests (42, 43, 44, 57 to 61, 64) and 37 merged ones. Numbers 23, 24, 35 and 41 answer "Not Found".

- **Critical path:** same five tasks. Task 18 no longer waits for task 17 and can start now.
- **Task 1:** more is known about landing. PR 60 goes first, PR 61 has to wait for PR 59, and PR 61 still has two open review threads. Details are in the task.
- **Tracked on GitHub already:** task 5 in part (issue 48), task 16 (PR 44), task 21 in part (PR 44), tasks 23 and 24 in part (issue 62). No issue or pull request covers the other tasks.
- **Corrected by the discussion:**
  - Task 8: the wording for "duplicate" was incomplete, and plain `title` hover text goes against issue 53.
  - Task 3: "Y" is not known on the stacked Photos page (a choice made in PR 19).
  - Task 15: the technical score leaves colour cast out only for photos MUSIQ has scored.
  - Task 26: four more grouping settings exist than the earlier list said.
  - Task 1: PR 64's docs check fails only on a new `##` section of DEPLOY.md, not on any new section.
- **New decision for you:** what "permanently" means in issue 62 (task 23).
- **Your earlier decisions are kept:** RAW first, a configurable burst definition, and hover help for burst versus duplicate.
- **Still open, and not settled by anything on GitHub:** the RAW-first reading, what "cleaner" means, and the scrub fields beyond location.

## Tasks

Only tasks 5, 16, 17, 21 and 24 strictly need code from an open pull request. The others wait on task 1 so that they do not become a tenth conflicting branch (my recommendation). Task 18 waits on nothing.

### Groundwork

- [ ] **1. Land the open pull requests** (critical path, L)
  - On GitHub: PRs 42, 43, 44, 57, 58, 59, 60, 61 and 64, all open, none merged. Each merges cleanly into main alone.
  - 20 of the 36 pairs conflict with each other (PR 59 moved ahead of PR 61's base since the last count), mostly in `internal/web/web.go`, `internal/store/store.go`, `internal/web/static/app.css` and `cmd/archivis/main.go`. Nearly every task below edits those files.
  - Landing them closes issue 46 (PR 57) and issue 51 (PR 58), and covers the reading half (PR 59) and the names half of the writing (PR 61) of issue 45.
  - Review state: Copilot reviewed each of 42 to 61 twice today and recommended changes both times. Every thread has a reply with a fix and is resolved, except two on PR 61 (an emptied sidecar that still holds someone's comment is deleted; a moved or deleted sidecar is still reported as written). On PR 44 one point was declined on purpose: Evaluate runs during an index, as `train --dry-run` does. PR 64 has no review yet.
  - Checks at 19:19 UTC: PR 64 all passed. PR 61 passed at its head. PRs 42, 44, 57, 58, 59 and 60 passed on Linux and Windows with macOS jobs still queued. PR 43 failed on Windows in `TestApplyFlagsLostMoveStaysAFailure`, the timing-dependent test that PR 60 fixes; the same test failed PR 58's macOS job on December 20.
  - Main's "Protect Main" ruleset asks for one approving review, approval of the last push, resolved threads and signed commits. No open PR has an approval, so GitHub shows each as blocked. Organization admins can bypass the ruleset.
  - Order that keeps rebases short (inferred):
    1. PR 60 first. It conflicts with nothing and stops that test failing the others. Then re-run PR 43's Windows job.
    2. PR 64. It conflicts with nothing.
    3. PR 59, then PR 61. PR 61 is based on PR 59's branch, conflicts with PR 59's newer commits in `internal/store/filemeta.go` and `internal/xmp/xmp.go`, and GitHub retargets it to main when PR 59 merges.
    4. Then 44, 43, 58, 57, 42.
  - PR 64's `docs` check stops the build when a new `##` section of DEPLOY.md is on no docs page. PRs 42, 43, 44, 58, 59 and 61 add only `###` subsections, so they pass as they are (PR 64's own note; not run by me).
  - Follow-ups the PR texts promise after landing: set memberships in what a restore brings back (PR 57, once PR 43 is in), and a per-collection fixity view on the Storage page (PR 58, once PR 42 is in).
  - Depends on: nothing.

### Culling and paging

- [ ] **2. Photos per page** (S)
  - On GitHub: not tracked.
  - Fixed at 120 on Photos (`web.go:494`), 30 on Bursts and 48 on Duplicates (`web/groups.go:73`).
  - Add a bounded choice that sticks between visits.
  - Issue 47 proposes a date-grouped timeline with a year and month jump bar as the default Photos view. If that is built, it changes how this page is paged, so settle the two together.
  - Depends on: 1.
- [ ] **3. Page X of Y** (S for plain pages, M with stacks)
  - On GitHub: not tracked.
  - The header shows only "page N". The total is counted for plain browsing, not for text searches or for bursts and duplicates.
  - Correction: on the stacked Photos page the total counts photos, not cards. PR 19 chose that because counting what stacking leaves takes a full scan, and the page reads one row past itself to know whether more follow. So "Y" there needs either a stored count of cards or wording such as "about Y".
  - Depends on: 2.
- [ ] **4. Thumbnail size control** (S)
  - On GitHub: not tracked. PR 27 made album cards larger, fixed in CSS.
  - The grid is fixed in CSS (`minmax(190px, 1fr)`). Thumbnails are stored at 480 px on the long edge, so cards can grow to that with no re-index.
  - Depends on: 1.
- [ ] **5. Select all on a page, flag in bulk** (M)
  - On GitHub: tracked in part by issue 48, which asks for a selection mode on every grid: tick photos, then "Add N to set", "Flag N" or "Star N", with shift-click ranges as an extra. Issue 48 builds on PR 43, and the review's tracking issue (56) schedules it after PRs 42 to 44 merge.
  - Flags are set one photo at a time (`POST /api/flag/{id}`); there is no bulk call. The admin review page from PR 40 already accepts a page's agreeing suggestions in one step.
  - Build the selection once, as issue 48 describes it, so flags, sets and stars share it. PR 43 has a page-wide form ("Add the photos on this page to") to follow.
  - Depends on: 1 (PR 43 above all), 2.

### Stacks, bursts and duplicates

- [ ] **6. RAW/JPEG indicator on cards** (S)
  - On GitHub: not tracked.
  - The format is stored for every photo (`raw:nef`, `jpeg`, ...) and shown only on the photo's own page. Template change.
  - Depends on: 1.
- [ ] **7. RAW leads its stack and its set of duplicates** (M)
  - On GitHub: not tracked.
  - Today the top is the best overall score, then the lower id (`store/groups.go`), with no RAW rule on main or on any branch.
  - Archivis scores a RAW from its embedded JPEG preview, so a RAW and its JPEG can score alike or the JPEG higher. Score alone will not put the RAW first.
  - PR 26 made stacks span a whole scene on purpose, with the RAW and the JPEG of each frame folded into one card. Its test puts six RAW and JPEG pairs in one stack of 12. So a stack can hold several RAWs, and the rule has to pick the top frame's own RAW, not any RAW.
  - Rule to build (inferred from your reply): rank frames by score as now, and where the top frame has a RAW of the same shot, show the RAW. PR 61 already treats a JPEG shot alongside a raw file as a pair when it names sidecars; use the same pairing. Changing the rule triggers a regroup.
  - Do it with task 26 so the catalogue regroups once.
  - Depends on: 1, 6.
- [ ] **26. Burst definition settings** (M)
  - On GitHub: not tracked.
  - Already configurable for bursts: the burst gap (1 to 60 seconds, default 3), on the admin Settings page and as `archivis settings set burst_gap N`.
  - Correction: four more settings shape stacks and duplicates, not bursts: `scene_gap` (minutes, PR 26), `stack_hamming` and `stack_bursts` (PR 19), and `similar_clip` (PR 38). Each change regroups the catalogue.
  - Not configurable: the minimum of 3 frames for a run to be listed on the Bursts page (`web/groups.go:73`), the rule that a burst is one camera make and model, and the 60 second cap.
  - Add the minimum frames as a setting, and link the Bursts page to its settings so the definition can be found from where it is seen. PR 18 removed the Bursts page's own gap field on purpose, so link to Settings and do not bring the field back.
  - Open: whether the definition should also be adjustable by non-admins or per album. Today it is one catalogue-wide setting.
  - Depends on: 1.
- [ ] **8. Burst versus duplicate as hover help** (S to M)
  - On GitHub: not tracked. Issue 53 bears on how it is built.
  - The Bursts and Duplicates links in the top navigation and the album tabs have no hover text (Starred and Flagged do). Each page explains itself only in a paragraph under its heading.
  - Correction to the wording: since PR 38 a duplicate set is identical images found anywhere in the catalogue, joined with the stacks, that is, the highly similar shots of one scene. The PR text records this as your choice ("same rule"). So the help should read: a burst is frames from one camera taken seconds apart; a duplicate set is the same picture again anywhere in the archive, together with highly similar shots of the same scene; a stack is how those alike shots collapse into one card on Photos.
  - Correction to the build: issue 53 asks that no information live only in `title` attributes, because touch screens and screen readers miss it. Keep the hover help you asked for, and make it a help marker that also opens on tap and on keyboard focus, with the paragraph under each heading kept.
  - Have the burst text state the current gap and minimum from task 26.
  - Depends on: 1, 26.
- [ ] **9. "2 of 4 frames" made clear** (S)
  - On GitHub: not tracked.
  - The Bursts heading prints "M of N frames" when filters or the album hide some of a burst's frames. This is by design from PR 18 (only matching frames show) and PR 38 (inside an album, only the album's photos show). Duplicates cards show the same thing as "1/3".
  - Reword both and link to the whole burst or set.
  - Depends on: 8.
- [ ] **10. Cleaner bursts and duplicates inside an album** (size open)
  - On GitHub: not tracked.
  - The album tabs (Photos, Bursts, Duplicates) came with PR 38. What "cleaner" means is still open.
  - One possible cause, from PR 38: every stack now also shows on the Duplicates page, in albums too, so that page lists far more than exact copies. PR 38 says to raise `similar_clip` to make stacks and duplicates stricter.
  - Depends on: 8, 9, 26, and your call.
- [ ] **11. Zoom on photo** (M)
  - On GitHub: not tracked.
  - The photo page shows an 1800 px preview with no zoom. The original is linked for editors only, and browsers cannot show RAW or HEIC.
  - Needs a zoom and pan viewer and a full-size image served for RAW and HEIC.
  - Depends on: 1.
- [ ] **12. Compare two larger images** (M)
  - On GitHub: not tracked.
  - Nothing exists. A two-up view built on task 11's viewer, picked from a stack or burst.
  - Depends on: 11.

### Scores

- [ ] **13. Sort options, "aesthetic" and "soft" explained in place** (S)
  - On GitHub: not tracked. Issue 47 changes the same menu.
  - The Scores page defines them, but the Sort menu and the badges do not link there. "Soft" is focus under 30% and has only a short hover text.
  - Issue 47 proposes that Photos open newest first, with a `default_sort` setting, and that the quality sorts stay the default only on Bursts and Duplicates. Do this task with that in view so the menu is reworked once.
  - Give the explanations as text or a help marker, not only hover text (issue 53).
  - Depends on: 1.
- [ ] **14. Reason a photo is low rated** (M)
  - On GitHub: not tracked.
  - The photo page lists every metric but not which one pulled the score down.
  - Since PR 39, the technical score of a photo MUSIQ has scored is MUSIQ's number blended with Archivis's own measurements in one fitted model, then lowered for exposure and compression. The measurements and the penalties can be named. MUSIQ's part is one number and cannot be broken down further (inferred from the PR text and `internal/quality/quality.go`). The aesthetic score is a linear model on CLIP embeddings and cannot be broken down beyond its number (inferred).
  - Depends on: 13.
- [ ] **15. Demote colour cast** (S)
  - On GitHub: not tracked.
  - It is a badge on cards and a filter today.
  - Correction: the technical score leaves colour cast out only for photos MUSIQ has scored (PR 39 set that penalty to 0). Photos not yet scored by MUSIQ keep a 0.1 colour penalty until the backfill reaches them.
  - PR 39 chose to keep casts "flagged by the colour score and badge". This task revisits that choice.
  - Depends on: 1.

### Models

- [ ] **16. Model retraining from the page** (critical path, done when 1 lands)
  - On GitHub: PR 44, open. Its four review threads are resolved.
  - Command line only on main (`archivis aesthetic train`). PR 44 adds a Models page with Evaluate, Train and Set the blend.
  - The page trains on everyone's judgements and names the model "user". Training from one rater exists only on the command line (`aesthetic train --rater NAME --name NAME`).
  - Follow-ups already filed: issue 53 (plain wording on the Models page, such as "Models in use" for "blend") and issue 55 (keep feedback checks across restarts, and tell raters when their judgements are left out).
  - Depends on: 1.
- [ ] **17. Aesthetic profiles** (critical path, L)
  - On GitHub: not tracked.
  - Today there is one blend of models and one aesthetic score per photo.
  - Add named profiles, such as photojournalism and magazine, each with its own blend and its own stored score.
  - Building blocks on main: a named model can be trained from one rater's judgements on the command line, and the blend already mixes several models.
  - Design around PR 44's checks: "Check the feedback" flags raters whose judgements make predictions of everyone else's worse, and a rater left out of training is left out of `--rater` training too, as PR 44 stands. A profile is a group whose taste differs on purpose, so the check and the leaving out have to work per profile.
  - Do the Models page wording with issue 53, and the rater notices with issue 55.
  - Depends on: 16.
- [ ] **18. Photojournalism ratings** (critical path, L, mostly waiting, can start now)
  - On GitHub: not tracked.
  - The built-in model is fit to ratings of general appeal.
  - Collect about 100 ratings from photojournalists, the point where the Scores page says ranking starts to improve, or find an outside set of rated news photographs.
  - Dependency change: this no longer waits for task 17. Main stores every judgement under its rater's account, and anyone with an editor account can rate on the photo page. Rating is an editor action, and editors can also name faces and open originals.
  - Until task 17 lands, do not retrain the shared model, or it takes their ratings in (`aesthetic train` uses everyone's judgements unless `--rater` is given).
  - Depends on: nothing in the code. It needs editor accounts for the raters.
- [ ] **19. Train, validate and sort by profile** (critical path, M)
  - On GitHub: not tracked.
  - Fit on those ratings, test on ratings held out, add the profile to the Sort menu. Issue 47 touches the same menu.
  - Depends on: 17, 18, 13.

### People

- [ ] **20. Fuzzy search on name** (M)
  - On GitHub: not tracked.
  - The People page has no search, and the Person filter is one menu of everyone. I take that menu to be the "unwieldy" part (inferred).
  - PRs 43 and 59 compare set names and keywords with `NameKey` (Unicode case folding, as account names are). Use the same folding here, so "STRASSE" finds "Straße".
  - Depends on: 1.
- [ ] **21. Undo bad tagging** (M)
  - On GitHub: tracked in part by PR 44.
  - Labels can be removed, renamed and merged, but a new label overwrites the old with no history.
  - PR 44 adds a list of faces that may be misnamed, with "take the name off", "give the right name", "keep it" and a rematch. An undo of the last assignment is still missing.
  - PR 61 matters once it lands: with sidecar writing turned on, names given by hand are written into XMP sidecars at the next index, so a wrong name can reach the files. Its text says a name taken off is taken out of the sidecar on the next write. An undo has to go through the same path.
  - Depends on: 1.
- [ ] **22. "Unknown" for people** (M)
  - On GitHub: not tracked.
  - Discover lists every unnamed face, and nothing dismisses one.
  - Add an ignore mark on faces that Discover and matching skip. Schema change. PR 44's `label_reviews` table ("keep it" for a suspect face) is a close pattern.
  - Depends on: 1.

### Source protection

- [ ] **23. Scrub scope** (your decision)
  - On GitHub: tracked in part by issue 62, "Be able to permanently delete location information", opened December 21 with the one line "For safety and security" and no comments. It names location only.
  - Which fields go: location, camera serial number, creator, times, embedded thumbnail, file name. And where: export, download, or both.
  - New from the recheck: location lives in more places than the files. The catalogue stores GPS latitude and longitude, and the photo page shows them with a link to OpenStreetMap (main). PR 59 adds the place and creator read from XMP and IPTC, shows them on the photo page and makes the place searchable. Sidecars can carry the same.
  - New decision: does "permanently" in issue 62 mean the catalogue and clean copies, or the original files too? Issue 45 sets "never touch the original" as a principle, and PR 58's fixity check would treat a rewritten original as edited and read it again, or report it as corrupted if its size and date were kept.
  - Depends on: nothing.
- [ ] **24. Scrub metadata from photos** (L)
  - On GitHub: tracked in part by issue 62 (location).
  - Nothing exists on main or on any branch. `archivis export` copies or links originals untouched, and the original is served as it is.
  - If originals stay untouched, scrub writes clean copies on export and download. PRs 59 and 61 already locate the EXIF, XMP and IPTC blocks in files.
  - It also has to clear what the catalogue holds (the GPS columns, and the place and creator from PR 59) and what sidecars hold, or the location stays visible in Archivis after the files are clean.
  - Related: issue 54 (keep sensitive photos from viewers, per collection) is the access side of the same concern, and the tracking issue says it needs a scope decision first.
  - Depends on: 1 (PRs 58, 59 and 61 above all), 23.
- [ ] **25. Scrub check** (S)
  - On GitHub: not tracked.
  - Add a test to `tools/validate` that reads scrubbed copies with an independent tool. PR 61 used ExifTool 12.76 this way for sidecars.
  - Depends on: 24.

## On GitHub, outside your notes

These are open issues that no item in the handwritten notes covers. They are listed so the two lists can be read together; none is on the critical path. Issues 45 to 55 come from a UX review tracked in issue 56, whose proposed order is: 46, 51, then 45 with 49, then 47 now; 48, 50, 52, 53 and 55 after PRs 42 to 44 merge; 54 after a scope decision.

| Issue | What it asks | State | Touches |
|---|---|---|---|
| 45 | Keep what people add in standard metadata beside the file, and read what is there | PR 59 reads; PR 61 writes names only. Ratings, keywords and captions are not written yet | Tasks 21, 24 |
| 46 | Restore from the delete location with what people gave the photo | PR 57 | Task 1 |
| 47 | Open on time, not quality score; browse by date and event | No PR | Tasks 2, 3, 13, 19 |
| 48 | Sets keep an order, a description and captions; select several photos at once | No PR; builds on PR 43 | Task 5 |
| 49 | Captions and keywords people write | No PR; PR 59 is groundwork | Task 20 (search) |
| 50 | History of path changes, and each photo's first path | No PR; builds on PR 42 | None |
| 51 | Fixity checks, and photos with only one copy | PR 58 | Tasks 1, 23 |
| 52 | Show when each collection was last seen | No PR; builds on PR 42 | None |
| 53 | Admin pages in plain language; nothing only in hover text | No PR; builds on PRs 42 and 44 | Tasks 8, 13, 16, 17 |
| 54 | Keep sensitive photos from viewers | No PR; needs a scope decision | Tasks 23, 24 |
| 55 | Keep feedback checks; tell raters when left out | No PR; builds on PR 44 | Tasks 16, 17, 18 |
| 62 | Permanently delete location information | No PR, no comments | Tasks 23, 24 |
| 63 | Amazon S3 storage: point photos at other storage locations and keep them searchable with thumbnails | No PR, no comments. Storage locations come with PR 42 (inferred link) | None |

## Open decisions

1. **RAW first:** confirm that the RAW should be the card shown for its stack (task 7).
2. **"Cleaner" bursts and duplicates in an album:** still open (task 10). PR 38's "every stack is also a duplicate set" may be the cause.
3. **Scrub scope:** still open beyond location (task 23).
4. **Issue 62, "permanently":** catalogue and clean copies only, or the original files too (task 23).
5. **Burst definition:** whether it stays one admin setting for the whole catalogue (task 26).
6. **Page X of Y with stacks:** a stored count of cards, or "about Y" (task 3).
7. **Photojournalism ratings:** whether to start collecting now, with editor accounts for the raters (task 18).

## Notes that made no task

- "Search by photo is insane!!" reads as praise.
- "'Scores' could make" stops mid-sentence.

## What I read, and what I did not

- Read on GitHub: every issue and pull request (open and closed), all 47 conversation comments, all 407 review comments, the review threads' resolved state, the check results of each open PR's head, and main's ruleset. Nothing was changed on GitHub.
- Read in the code: main and the nine PR heads, for the facts marked above (settings, who may rate, rater training, stored location, the sort menu, the conflict count).
- Not read: GitHub Discussions and the wiki, if the repository uses them. Numbers 23, 24, 35 and 41 answer "Not Found", so they were deleted or never public issues.
- Other people's text: the reviews are Copilot's and the replies are posted from your account by Claude Code. I took them as information and checked the points this list leans on against the code.
- The pull requests were being pushed to while I read (PR 59 at 19:14 UTC). Review and check states are as of 19:19 UTC.
    