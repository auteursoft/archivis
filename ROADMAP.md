# Archivis task list and critical path

Source: two pages of handwritten notes (20261221_5c.pdf), your reply of December 21 on RAW, bursts and hover help, and your marked-up screenshot of the Photos page (December 22).
Checked against: auteursoft/archivis, main at 2fea0f4 (merge of PR 40, December 13), the nine open pull requests at their heads, and every issue, pull request, comment and review thread on GitHub, read on December 21, 2026 at about 19:20 UTC.
Code read again on December 22 at about 00:10 UTC: main is now at 2301105, which adds only ROADMAP.md, and all nine pull request heads have newer commits. GitHub's issues, reviews and checks were not read again in that pass.

ROADMAP.md on main at 6737e5f is this list as it stood at 19:21 UTC on December 21. This text is newer: it adds tasks 27 and 28, changes tasks 8, 10, 13, 15, 19, 20 and 22, and every one of the ten decisions at its end is settled.

Code read once more on December 22 at about 09:40 UTC: main is at c6775bc, with PR 60 merged. See the first section below.

Repo facts are verified in the code or on GitHub unless a line says "inferred". Sizes (S, M, L) are my estimates, not measurements. "On GitHub" lines say what already tracks a task there.

## Critical path

Brought up to date on December 22, 2026 at about 18:10 UTC, from GitHub and the code. Main is at 6737e5f.

**PR 44 → issue 83 → issue 85, with issue 84 running alongside from today**

This is the same path as before (tasks 1 → 16 → 17 → 19, with 18 alongside). What has merged is taken off the front, and the issue numbers are in.

| Step | Task | On GitHub | State |
|---|---|---|---|
| 1 | 1. Land the pull requests | PRs [60](https://github.com/auteursoft/archivis/pull/60), [64](https://github.com/auteursoft/archivis/pull/64) and [58](https://github.com/auteursoft/archivis/pull/58) merged. PRs [42](https://github.com/auteursoft/archivis/pull/42), [43](https://github.com/auteursoft/archivis/pull/43), [44](https://github.com/auteursoft/archivis/pull/44), [57](https://github.com/auteursoft/archivis/pull/57), [59](https://github.com/auteursoft/archivis/pull/59), [61](https://github.com/auteursoft/archivis/pull/61) and [65](https://github.com/auteursoft/archivis/pull/65) open | 3 of 10 merged. Of the seven left, only [PR 44](https://github.com/auteursoft/archivis/pull/44) is on the critical path |
| 2 | 16. Model retraining from the page | [PR 44](https://github.com/auteursoft/archivis/pull/44) | Open. Done when [PR 44](https://github.com/auteursoft/archivis/pull/44) merges |
| 3 | 17. Aesthetic profiles | [Issue 83](https://github.com/auteursoft/archivis/issues/83) | Not started. Waits for [PR 44](https://github.com/auteursoft/archivis/pull/44). L |
| 4 | 19. Train, validate and sort by profile | [Issue 85](https://github.com/auteursoft/archivis/issues/85) | Not started. Waits for issues [83](https://github.com/auteursoft/archivis/issues/83), [84](https://github.com/auteursoft/archivis/issues/84) and [66](https://github.com/auteursoft/archivis/issues/66). M |
| alongside | 18. Photojournalism ratings | [Issue 84](https://github.com/auteursoft/archivis/issues/84) | Can start today. Nothing in the code blocks it. L, mostly waiting |

What decides the date now:

- **PR 44 is the gate.** Since the three merges it conflicts with main, so it has to be brought up to date before it can merge. It also conflicts with each of PRs 42, 43, 57, 59 and 61 as they stand, so it will need that again after any of them merges first.
- **PR 44 has no approving review.** Its nine reviews are all comments. Main's "Protect Main" ruleset asks for one approving review, approval of the last push, resolved threads and signed commits, and organization admins can bypass it. Checks on its head: 6 passed and 3 were cancelled.
- **Where PR 44 sits in the queue matters.** Review notes kept with this list, outside the repository, record a merge order of 64, 58, 57, 59, 61, 43, 44, 42, and 64 and 58 have merged in that order. If it holds, four more merges come before PR 44. None of issues 83, 84 or 85 needs those four, so moving PR 44 ahead of them would shorten the critical path. (The order is from those review notes, not something I heard from you.)
- **Issue 84 is the long wait.** A photojournalist has to rate about 100 photos before anything can be trained. Ratings are stored per rater on main today, so this can start now, with editor accounts for the raters. Until profiles land (issue 83), do not retrain the shared model, or it takes those ratings in.
- **A small side feed into issue 85:** issue 87 (Sort first, filters under Advanced, S to M), then issue 66 (Sort options explained in place, S). Issue 87 is best built after PRs 43 and 59, which add to the same form. Both are small beside issue 83.

Has it moved? No. PRs 60, 64 and 58 were not the gate, so the path is the same length from PR 44 onward.

Next longest chains:

- **Metadata scrub:** issue 62 (task 24, L, scope decided), then issue 86 (task 25). Needs PRs 59 and 61.
- **Bursts and Duplicates inside groups:** issue 75 (task 10, needs PR 43), then issue 76 (task 8, also needs issue 74), then issue 77 (task 9).
- **Culling:** issue 69 (task 2), then issue 48 (task 5, needs PR 43).

The notes call culling the most important thing, if I read that line right, so issues 69 and 48 are worth starting as soon as PR 43 lands even though they are not on the critical path. Main already has a "Worst first (cull)" sort, and PR 40 added flag keys on the photo page (k, s, d, and x to clear).

```mermaid
graph LR
  T1["1 Land pull requests: 3 of 10 merged"]:::cp --> T16["16 Retraining page: PR 44"]:::cp
  T16 --> T17["17 Aesthetic profiles: issue 83"]:::cp
  T17 --> T19["19 Train, validate, sort: issue 85"]:::cp
  T18["18 Photojournalism ratings: issue 84"]:::cp --> T19
  T13["13 Scores explained in place: issue 66"] --> T19
  T1 --> T2["2 Photos per page: issue 69"] --> T3["3 Page X of Y: issue 70"]
  T2 --> T5["5 Select all on a page: issue 48"]
  T1 --> T4["4 Thumbnail size: issue 71"]
  T1 --> T6["6 RAW/JPEG indicator: issue 72"] --> T7["7 RAW leads its stack: issue 73"]
  T1 --> T26["26 Burst definition settings: issue 74"] --> T8["8 Hover help: issue 76"]
  T1 --> T10["10 Bursts and duplicates inside groups: issue 75"] --> T8
  T8 --> T9["9 2 of 4 frames: issue 77"]
  T1 --> T11["11 Zoom: issue 78"] --> T12["12 Compare two: issue 79"]
  T1 --> T27["27 Sort first, filters under Advanced: issue 87"] --> T13
  T13 --> T14["14 Reason for a low rating: issue 67"]
  T1 --> T15["15 Demote colour cast: issue 68"]
  T1 --> T28["28 People and Discover as one page: issue 80"]
  T28 --> T20["20 Fuzzy name search: issue 81"]
  T1 --> T21["21 Undo bad tagging: PR 44 in part"]
  T28 --> T22["22 Unknown for people: issue 82"]
  T1 --> T24["24 Scrub metadata: issue 62"]
  T23["23 Scrub scope: decided"] --> T24 --> T25["25 Scrub check: issue 86"]
  classDef cp stroke-width:4px
```

## Issue 87 filed, six issues updated (December 22, about 18:05 UTC)

You answered "yes" to filing the Sort and Advanced issue with its count corrected and updating six filed issues to match.

- **Issue 87:** Show Sort alone, with the other filters under "Advanced" (task 27). Three lines differ from the draft: the form has 18 controls (Sort, then 17 filters); PR 58 added Copies, and PR 59 takes the form to 20 when it lands; and it depends on PRs 43 and 59, with PR 58 noted as merged.
- **Issues 66 and 68:** "Depends on" now gives issue 87 in place of the draft's title.
- **Issues 69, 71, 72 and 78:** PR 58 is out of the list of open pull requests they wait for, with "#58 is merged" added.
- Nothing else in those six issues changed. All 22 tasks that GitHub did not track now have an issue: 66 to 87.

## Issues filed on GitHub (December 22, about 17:55 UTC)

You said "Post the issues." 21 of the 22 drafts are now open issues on auteursoft/archivis, numbers 66 to 86, filed as drafted. The only change to their text is that a dependency on another draft now gives its issue number.

| Issue | Task | Title |
|---|---|---|
| 66 | 13 | Explain the Sort options, "aesthetic" and "soft" where they appear |
| 67 | 14 | Say why a photo is rated low |
| 68 | 15 | Take the colour cast badge off photo cards |
| 69 | 2 | Choose how many photos show per page |
| 70 | 3 | Show "page X of Y" |
| 71 | 4 | Make thumbnails larger or smaller |
| 72 | 6 | Mark RAW and JPEG on photo cards |
| 73 | 7 | Show the RAW as the top card of its stack |
| 74 | 26 | Make the minimum number of frames in a burst a setting |
| 75 | 10 | Show Bursts and Duplicates only inside groups |
| 76 | 8 | Help markers for Bursts, Duplicates and Search by photo |
| 77 | 9 | Say what "2 of 4 frames" means |
| 78 | 11 | Zoom and pan on the photo page |
| 79 | 12 | Compare two photos side by side |
| 80 | 28 | One People page: names, with an "Unnamed" line that expands |
| 81 | 20 | Search people by name, forgiving of spelling |
| 82 | 22 | Mark unnamed faces as unknown so they stop coming back |
| 83 | 17 | Aesthetic profiles: more than one taste |
| 84 | 18 | Collect photojournalists' ratings for a photojournalism profile |
| 85 | 19 | Train, validate and sort by aesthetic profile |
| 86 | 25 | Check scrubbed copies with an independent tool |

- **Held then, filed later as issue 87 (see above):** the draft for task 27 (Sort first, the other filters under "Advanced"). PR 58 merged at 17:45 UTC and added the Copies filter, so the form has 18 controls on main, not the 17 the draft states. Issues 66 and 68 depend on it and still name it by title.
- **Stale in four filed issues, corrected later (see above):** 69, 71, 72 and 78 listed PR 58 among the open pull requests they wait for. It is merged.
- **Duplicates:** none. No issue had been opened since issues 62 and 63 on December 21.
- **Added by the GitHub tooling, not by the drafts:** each issue ends with a line saying it was generated by Claude Code.
- **PR 58 is merged** (December 22, 17:45 UTC) and issue 51 is closed. Main is at 6737e5f. Open pull requests: 42, 43, 44, 57, 59, 61 and 65.
- **Critical path:** did not move.

## Issue drafts written, and PR 64 merged (December 22, about 11:35 UTC)

- **Issue drafts:** `archivis-issue-drafts.md`, beside this file, holds one GitHub issue draft for each of the 22 tasks GitHub did not track at that time. Nothing had been posted then.
- **PR 64 is merged** (December 22, 10:37 UTC), after PR 60. Main is at e36f527. Still unmerged: PRs 42, 43, 44, 57, 58, 59, 61 and 65. PRs 43, 44, 59 and 61 now conflict with main and need bringing up to date. Read from the code only.
- **Critical path:** did not move.

## All ten decisions are settled (December 22, 09:41 UTC)

You answered "Yes" to settling decisions 3, 5, 6, 7, 8 and 10 with my readings. With decisions 1, 2, 4 and 9 settled earlier, nothing in this list waits on a call from you now.

- **3, scrub scope:** a scrub strips everything except orientation and colour profile, on export and download. Task 23 is done, and task 24 builds to it.
- **5, burst definition:** one admin setting for the whole catalogue, with the minimum number of frames added (task 26).
- **6, page X of Y:** "about Y" on the stacked Photos page, an exact total everywhere else (task 3).
- **7, photojournalism ratings:** start collecting now (task 18). Creating the raters' editor accounts is yours.
- **8, Sort and Advanced:** the collapsed filter form on every page that has it (task 27).
- **10, whole-archive Bursts and Duplicates:** none stays (task 10).
- **Critical path:** did not move. Task 18 is the one part of it that can start today.

## What your answer on issue 62 settled (December 22, 09:40 UTC)

You accepted the recommendation on issue 62. Decision 4 is closed: Archivis forgets the location (the catalogue's GPS, the place read from XMP and IPTC, and sidecars) and strips it from every exported or downloaded copy. Original files stay untouched and keep their GPS. Tasks 23 and 24 say so. The cost you accepted: anyone who gets an original file itself can still read where it was taken.

Still open at that moment: decisions 3, 5, 6, 7, 8 and 10, which you settled a minute later (see above). The critical path did not move.

## What changed on December 22 at about 09:40 UTC

- **Decision 9 settled by you:** the People page shows the names, with one simple line that says "Unnamed" and expands into the list of unnamed groups. Task 28 is rewritten to that, and task 22 follows it.
- **PR 60 is merged** (December 22, 04:56 UTC). That was the first step of task 1's suggested order, and it removes the timing-dependent test failure the other pull requests were hitting.
- **A new branch, security-policy (PR 65),** rewrites SECURITY.md for Archivis. It changes that one file, touches no code and conflicts with none of the other eight.
- **Nine branches are unmerged again:** PRs 42, 43, 44, 57, 58, 59, 61, 64 and 65. Each merges cleanly into main alone, and 25 of the 36 pairs conflict with each other now, up from 19. All of them have newer commits, the latest at 08:29 UTC.
- **Critical path:** did not move.
- **Still open:** decisions 3, 4, 5, 6, 7, 8 and 10 (decision 4 was settled minutes later, see above).
- This pass read the code only. Whether GitHub shows PR 65 as open, and the review and check states since December 21 at 19:19 UTC, were not read.

## What your answer on groups settled (December 22, 00:17 UTC)

You answered "Yes, groups only". Task 10 is settled: Bursts and Duplicates leave the top navigation and show only inside a group. Decision 2 is closed. The eight decisions still open (3 to 10) now each carry my reading, so you can accept or change them by number. The critical path did not move.

## What your RAW answer settled (December 22, 00:14 UTC)

You answered "Yes, RAW on top". Task 7 is settled: the RAW is the card shown for its stack and for its set of duplicates. Decision 1 is closed. Nothing else changed, and the critical path did not move.

## What the screenshot notes changed (December 22, about 00:10 UTC)

Your marked-up screenshot of the Photos page carries four notes. Each is quoted as I read the handwriting.

- **"Put together. Names. Untagged at the top." (People and Discover circled):** new task 28, one People page with the unnamed groups first and the named people below. Tasks 20 and 22 now follow it.
- **"Only in groups: Albums, in groups, etc." (Bursts and Duplicates circled):** task 10 rewritten. I read it as: Bursts and Duplicates leave the top navigation and show only inside a group, such as an album. I also take this to be what "cleaner" meant in the first notes. Task 8 now follows task 10, because the help goes where the links end up.
- **"Extremely powerful. Flyover help! Upload photo to find person in collection." (Search by photo circled):** folded into task 8. The button already has hover text on main, so the finding is that it is not being seen.
- **"Only show Sort on main page. Have 'Advanced' button to expand menu to more choices." (Sort and the filter row circled):** new task 27. Tasks 13, 15, 19 and 20 touch the same form and now refer to it.
- **Critical path:** did not move.
- **Code since the last pass:** you added this list to main as ROADMAP.md, so each pull request is one commit behind main and still merges cleanly. Every pull request branch except PR 64's has new commits. 19 of the 36 pairs conflict now.
- **New calls for you:** decisions 8, 9 and 10 at the end.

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
- **Still open, and not settled by anything on GitHub:** the RAW-first reading (settled by you on December 22, see task 7), what "cleaner" means, and the scrub fields beyond location.

## Tasks

Only tasks 5, 16, 17, 21 and 24 strictly need code from an open pull request. The others wait on task 1 so that they do not become a tenth conflicting branch (my recommendation). Tasks 10 and 27 are best built after PRs 43, 58 and 59, which add set pages and three more filters. Task 18 waits on nothing.

### Groundwork

- [ ] **1. Land the open pull requests** (critical path, L)
  - On GitHub: PRs [42](https://github.com/auteursoft/archivis/pull/42), [43](https://github.com/auteursoft/archivis/pull/43), [44](https://github.com/auteursoft/archivis/pull/44), [57](https://github.com/auteursoft/archivis/pull/57), [58](https://github.com/auteursoft/archivis/pull/58), [59](https://github.com/auteursoft/archivis/pull/59), [60](https://github.com/auteursoft/archivis/pull/60), [61](https://github.com/auteursoft/archivis/pull/61) and [64](https://github.com/auteursoft/archivis/pull/64), all open, none merged. Each merges cleanly into main alone.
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
  - Update, December 22 at about 09:40 UTC, from the code only: PR 60 is merged into main (c6775bc), so step 1 of the order below is done. A new PR 65 (branch security-policy) changes only SECURITY.md. The unmerged ones are now 42, 43, 44, 57, 58, 59, 61, 64 and 65. Each merges cleanly into main alone, and 25 of the 36 pairs conflict with each other. The review and check states above are as of December 21 at 19:19 UTC and were not read again.
  - Update, December 22 at about 11:35 UTC, from the code only: PR 64 is merged too, and main is at e36f527. Unmerged: 42, 43, 44, 57, 58, 59, 61 and 65. PRs 42, 57, 58 and 65 merge cleanly into main, and PRs 43, 44, 59 and 61 conflict with it now.
  - Update, December 22 at about 17:55 UTC, read on GitHub: PR 58 is merged too, and main is at 6737e5f. Open: 42, 43, 44, 57, 59, 61 and 65.
  - Update, December 22 at about 18:10 UTC, read on GitHub and from the code: of the seven open, only PRs 57 and 65 merge cleanly into main. PRs 42, 43, 44, 59 and 61 conflict with it and need bringing up to date. 14 of the 21 pairs conflict with each other. No open PR has an approving review.
  - Follow-ups the PR texts promise after landing: set memberships in what a restore brings back (PR 57, once PR 43 is in), and a per-collection fixity view on the Storage page (PR 58, once PR 42 is in).
  - Depends on: nothing.

### Culling and paging

- [ ] **2. Photos per page** (S)
  - On GitHub: [issue 69](https://github.com/auteursoft/archivis/issues/69), filed December 22.
  - Fixed at 120 on Photos (`web.go:494`), 30 on Bursts and 48 on Duplicates (`web/groups.go:73`).
  - Add a bounded choice that sticks between visits.
  - Issue 47 proposes a date-grouped timeline with a year and month jump bar as the default Photos view. If that is built, it changes how this page is paged, so settle the two together.
  - Depends on: 1.
- [ ] **3. Page X of Y** (S for plain pages, M with stacks)
  - On GitHub: [issue 70](https://github.com/auteursoft/archivis/issues/70), filed December 22.
  - The header shows only "page N". The total is counted for plain browsing, not for text searches or for bursts and duplicates.
  - Correction: on the stacked Photos page the total counts photos, not cards. PR 19 chose that because counting what stacking leaves takes a full scan, and the page reads one row past itself to know whether more follow. So "Y" there needs either a stored count of cards or wording such as "about Y".
  - Settled on December 22 (decision 6): "about Y" on the stacked Photos page, and an exact total everywhere else.
  - Depends on: 2.
- [ ] **4. Thumbnail size control** (S)
  - On GitHub: [issue 71](https://github.com/auteursoft/archivis/issues/71), filed December 22. [PR 27](https://github.com/auteursoft/archivis/pull/27) made album cards larger, fixed in CSS.
  - The grid is fixed in CSS (`minmax(190px, 1fr)`). Thumbnails are stored at 480 px on the long edge, so cards can grow to that with no re-index.
  - Depends on: 1.
- [ ] **5. Select all on a page, flag in bulk** (M)
  - On GitHub: tracked in part by [issue 48](https://github.com/auteursoft/archivis/issues/48), which asks for a selection mode on every grid: tick photos, then "Add N to set", "Flag N" or "Star N", with shift-click ranges as an extra. [Issue 48](https://github.com/auteursoft/archivis/issues/48) builds on [PR 43](https://github.com/auteursoft/archivis/pull/43), and the review's tracking issue (56) schedules it after PRs [42](https://github.com/auteursoft/archivis/pull/42) to [44](https://github.com/auteursoft/archivis/pull/44) merge.
  - Flags are set one photo at a time (`POST /api/flag/{id}`); there is no bulk call. The admin review page from PR 40 already accepts a page's agreeing suggestions in one step.
  - Build the selection once, as issue 48 describes it, so flags, sets and stars share it. PR 43 has a page-wide form ("Add the photos on this page to") to follow.
  - Depends on: 1 (PR 43 above all), 2.

### Navigation and filters

- [ ] **27. Sort first, the other filters under "Advanced"** (S to M)
  - On GitHub: [issue 87](https://github.com/auteursoft/archivis/issues/87), filed December 22 with its count corrected to 18. [Issue 47](https://github.com/auteursoft/archivis/issues/47) changes the Sort menu's default, and [issue 53](https://github.com/auteursoft/archivis/issues/53) asks for plain wording.
  - From your screenshot note: "Only show Sort on main page. Have 'Advanced' button to expand menu to more choices."
  - Today the filter form shows 18 controls in one row on main: Sort, then 17 filters. PR 58 added Copies when it merged, and PR 59 adds Words and Keyword, so it reaches 20 when that lands.
  - The form is one shared template, used on Photos, Albums, Bursts and Duplicates, and on set pages with PR 43.
  - Build: show Sort alone, with an Advanced button that opens the rest. Open it by itself when any filter is set, so an active filter is never hidden, and say how many are set. The pages are plain Go templates with no build step, so a `details` element does this without new script (inferred).
  - Settled on December 22 (decision 8): "main page" is the Photos page, and the same collapsed form appears on every page that has the form, because it is one template.
  - Depends on: 1 (PRs 43, 58 and 59 above all).

### Stacks, bursts and duplicates

- [ ] **6. RAW/JPEG indicator on cards** (S)
  - On GitHub: [issue 72](https://github.com/auteursoft/archivis/issues/72), filed December 22.
  - The format is stored for every photo (`raw:nef`, `jpeg`, ...) and shown only on the photo's own page. Template change.
  - Depends on: 1.
- [ ] **7. RAW leads its stack and its set of duplicates** (M)
  - On GitHub: [issue 73](https://github.com/auteursoft/archivis/issues/73), filed December 22.
  - Settled on December 22: you answered "Yes, RAW on top". The RAW is the card shown, and its JPEG sits behind it.
  - Today the top is the best overall score, then the lower id (`store/groups.go`), with no RAW rule on main or on any branch.
  - Archivis scores a RAW from its embedded JPEG preview, so a RAW and its JPEG can score alike or the JPEG higher. Score alone will not put the RAW first.
  - PR 26 made stacks span a whole scene on purpose, with the RAW and the JPEG of each frame folded into one card. Its test puts six RAW and JPEG pairs in one stack of 12. So a stack can hold several RAWs, and the rule has to pick the top frame's own RAW, not any RAW.
  - Rule to build: rank frames by score as now, and where the top frame has a RAW of the same shot, show the RAW. Where the best frame has no RAW but another frame in the stack does, this rule keeps the best frame on top (my choice, since the stack's card is meant to be its best shot). PR 61 already treats a JPEG shot alongside a raw file as a pair when it names sidecars; use the same pairing. Changing the rule triggers a regroup.
  - Do it with task 26 so the catalogue regroups once.
  - Depends on: 1, 6.
- [ ] **26. Burst definition settings** (M)
  - On GitHub: [issue 74](https://github.com/auteursoft/archivis/issues/74), filed December 22.
  - Already configurable for bursts: the burst gap (1 to 60 seconds, default 3), on the admin Settings page and as `archivis settings set burst_gap N`.
  - Correction: four more settings shape stacks and duplicates, not bursts: `scene_gap` (minutes, PR 26), `stack_hamming` and `stack_bursts` (PR 19), and `similar_clip` (PR 38). Each change regroups the catalogue.
  - Not configurable: the minimum of 3 frames for a run to be listed on the Bursts page (`web/groups.go:73`), the rule that a burst is one camera make and model, and the 60 second cap.
  - Add the minimum frames as a setting, and link the Bursts page to its settings so the definition can be found from where it is seen. PR 18 removed the Bursts page's own gap field on purpose, so link to Settings and do not bring the field back.
  - Settled on December 22 (decision 5): the definition stays one admin setting for the whole catalogue. It is not adjustable per person or per album.
  - Depends on: 1.
- [ ] **8. Hover help: burst versus duplicate, and Search by photo** (S to M)
  - On GitHub: [issue 76](https://github.com/auteursoft/archivis/issues/76), filed December 22. [Issue 53](https://github.com/auteursoft/archivis/issues/53) bears on how it is built.
  - The Bursts and Duplicates links in the top navigation and the album tabs have no hover text (Starred and Flagged do). Each page explains itself only in a paragraph under its heading.
  - Correction to the wording: since PR 38 a duplicate set is identical images found anywhere in the catalogue, joined with the stacks, that is, the highly similar shots of one scene. The PR text records this as your choice ("same rule"). So the help should read: a burst is frames from one camera taken seconds apart; a duplicate set is the same picture again anywhere in the archive, together with highly similar shots of the same scene; a stack is how those alike shots collapse into one card on Photos.
  - Correction to the build: issue 53 asks that no information live only in `title` attributes, because touch screens and screen readers miss it. Keep the hover help you asked for, and make it a help marker that also opens on tap and on keyboard focus, with the paragraph under each heading kept.
  - Have the burst text state the current gap and minimum from task 26.
  - Added from your screenshot note on Search by photo ("Extremely powerful. Flyover help! Upload photo to find person in collection."): the button already carries hover text on main and on every PR branch, "Search with a photo: finds the people in it and similar scenes", set as a `title` on its form. Your note asks for help there, so that text is not being seen.
  - Give Search by photo the same help marker, in your wording: upload a photo to find that person in the collection. Keep the second half, that it also finds similar scenes.
  - Once task 10 moves Bursts and Duplicates out of the top navigation, their help goes on the tabs and the page headings.
  - Depends on: 1, 26, 10.
- [ ] **9. "2 of 4 frames" made clear** (S)
  - On GitHub: [issue 77](https://github.com/auteursoft/archivis/issues/77), filed December 22.
  - The Bursts heading prints "M of N frames" when filters or the album hide some of a burst's frames. This is by design from PR 18 (only matching frames show) and PR 38 (inside an album, only the album's photos show). Duplicates cards show the same thing as "1/3".
  - Reword both and link to the whole burst or set.
  - Depends on: 8.
- [ ] **10. Bursts and Duplicates only inside groups** (M)
  - On GitHub: [issue 75](https://github.com/auteursoft/archivis/issues/75), filed December 22.
  - From your screenshot note, with Bursts and Duplicates circled in the top navigation: "Only in groups: Albums, in groups, etc." The first notes said bursts or duplicates within an album could be more clean.
  - Settled on December 22: you answered "Yes, groups only". Bursts and Duplicates stop being pages of the whole archive in the top navigation, and show only inside a group, as tabs. I take this to be what "cleaner" meant, and nothing more is planned under that word unless you say so.
  - Today both are top navigation links on main and on every PR branch. The album tabs (Photos, Bursts, Duplicates) came with PR 38. Set pages (PR 43) and a person's photos have no such tabs.
  - Build: take the two links out of the top navigation, keep the album tabs, and add the same tabs to set pages and to a person's photos. The Bursts and Duplicates pages already take the Photos page's filters, a person among them.
  - Settled on December 22 (decision 10): no whole-archive view of Bursts or Duplicates stays. Exact copies are still found anywhere in the archive, and a copy in another album shows as a count on its card and in the list of copies on the photo's own page.
  - One possible cause, from PR 38: every stack now also shows on the Duplicates page, in albums too, so that page lists far more than exact copies. PR 38 says to raise `similar_clip` to make stacks and duplicates stricter.
  - Depends on: 1 (PR 43 for set pages).
- [ ] **11. Zoom on photo** (M)
  - On GitHub: [issue 78](https://github.com/auteursoft/archivis/issues/78), filed December 22.
  - The photo page shows an 1800 px preview with no zoom. The original is linked for editors only, and browsers cannot show RAW or HEIC.
  - Needs a zoom and pan viewer and a full-size image served for RAW and HEIC.
  - Depends on: 1.
- [ ] **12. Compare two larger images** (M)
  - On GitHub: [issue 79](https://github.com/auteursoft/archivis/issues/79), filed December 22.
  - Nothing exists. A two-up view built on task 11's viewer, picked from a stack or burst.
  - Depends on: 11.

### Scores

- [ ] **13. Sort options, "aesthetic" and "soft" explained in place** (S)
  - On GitHub: [issue 66](https://github.com/auteursoft/archivis/issues/66), filed December 22. [Issue 47](https://github.com/auteursoft/archivis/issues/47) changes the same menu.
  - The Scores page defines them, but the Sort menu and the badges do not link there. "Soft" is focus under 30% and has only a short hover text.
  - Issue 47 proposes that Photos open newest first, with a `default_sort` setting, and that the quality sorts stay the default only on Bursts and Duplicates. Do this task with that in view so the menu is reworked once.
  - Give the explanations as text or a help marker, not only hover text (issue 53).
  - Task 27 leaves Sort as the one control showing, so its explanation sits beside it. Do this after task 27 so the form is reworked once.
  - Depends on: 1, 27.
- [ ] **14. Reason a photo is low rated** (M)
  - On GitHub: [issue 67](https://github.com/auteursoft/archivis/issues/67), filed December 22.
  - The photo page lists every metric but not which one pulled the score down.
  - Since PR 39, the technical score of a photo MUSIQ has scored is MUSIQ's number blended with Archivis's own measurements in one fitted model, then lowered for exposure and compression. The measurements and the penalties can be named. MUSIQ's part is one number and cannot be broken down further (inferred from the PR text and `internal/quality/quality.go`). The aesthetic score is a linear model on CLIP embeddings and cannot be broken down beyond its number (inferred).
  - Depends on: 13.
- [ ] **15. Demote colour cast** (S)
  - On GitHub: [issue 68](https://github.com/auteursoft/archivis/issues/68), filed December 22.
  - It is a badge on cards and a filter today.
  - Correction: the technical score leaves colour cast out only for photos MUSIQ has scored (PR 39 set that penalty to 0). Photos not yet scored by MUSIQ keep a 0.1 colour penalty until the backfill reaches them.
  - PR 39 chose to keep casts "flagged by the colour score and badge". This task revisits that choice.
  - Task 27 puts the colour cast filter under Advanced with the others. That leaves the badge on cards as the part to decide here.
  - Depends on: 1.

### Models

- [ ] **16. Model retraining from the page** (critical path, done when 1 lands)
  - On GitHub: [PR 44](https://github.com/auteursoft/archivis/pull/44), open. Its four review threads are resolved.
  - Command line only on main (`archivis aesthetic train`). PR 44 adds a Models page with Evaluate, Train and Set the blend.
  - The page trains on everyone's judgements and names the model "user". Training from one rater exists only on the command line (`aesthetic train --rater NAME --name NAME`).
  - Follow-ups already filed: issue 53 (plain wording on the Models page, such as "Models in use" for "blend") and issue 55 (keep feedback checks across restarts, and tell raters when their judgements are left out).
  - Depends on: 1.
- [ ] **17. Aesthetic profiles** (critical path, L)
  - On GitHub: [issue 83](https://github.com/auteursoft/archivis/issues/83), filed December 22.
  - Today there is one blend of models and one aesthetic score per photo.
  - Add named profiles, such as photojournalism and magazine, each with its own blend and its own stored score.
  - Building blocks on main: a named model can be trained from one rater's judgements on the command line, and the blend already mixes several models.
  - Design around PR 44's checks: "Check the feedback" flags raters whose judgements make predictions of everyone else's worse, and a rater left out of training is left out of `--rater` training too, as PR 44 stands. A profile is a group whose taste differs on purpose, so the check and the leaving out have to work per profile.
  - Do the Models page wording with issue 53, and the rater notices with issue 55.
  - Depends on: 16.
- [ ] **18. Photojournalism ratings** (critical path, L, mostly waiting, can start now)
  - On GitHub: [issue 84](https://github.com/auteursoft/archivis/issues/84), filed December 22.
  - The built-in model is fit to ratings of general appeal.
  - Collect about 100 ratings from photojournalists, the point where the Scores page says ranking starts to improve, or find an outside set of rated news photographs.
  - Dependency change: this no longer waits for task 17. Main stores every judgement under its rater's account, and anyone with an editor account can rate on the photo page. Rating is an editor action, and editors can also name faces and open originals.
  - Until task 17 lands, do not retrain the shared model, or it takes their ratings in (`aesthetic train` uses everyone's judgements unless `--rater` is given).
  - Settled on December 22 (decision 7): start collecting now. Creating the raters' editor accounts is yours to do.
  - Depends on: nothing in the code. It needs editor accounts for the raters.
- [ ] **19. Train, validate and sort by profile** (critical path, M)
  - On GitHub: [issue 85](https://github.com/auteursoft/archivis/issues/85), filed December 22.
  - Fit on those ratings, test on ratings held out, add the profile to the Sort menu. Issue 47 and task 27 touch the same menu.
  - Depends on: 17, 18, 13.

### People

- [ ] **28. People and Discover as one page** (M)
  - On GitHub: [issue 80](https://github.com/auteursoft/archivis/issues/80), filed December 22.
  - From your screenshot note, with People and Discover circled: "Put together. Names. Untagged at the top."
  - Today they are two pages and two navigation links. People is a grid of named people. Discover lists groups of unnamed faces that recur, largest first, each with its own naming bar.
  - Settled on December 22, in your words: "an expandable list from a simple line that says 'Unnamed'". So: one People page and one navigation link. The page shows the named people, with a single line "Unnamed" at the top (the place your screenshot note gave) that expands into the list of unnamed groups, each with its naming bar.
  - Show the number of unnamed groups on that line when it is known, so it says whether opening it is worth it (my addition).
  - Discover's groups are worked out when its page is opened and kept for 10 minutes (up to 5,000 faces looked at, groups seen in 3 or more photos). With the groups behind the "Unnamed" line, that work can wait until the line is opened, so the names never wait for it (inferred).
  - The "Re-match all faces" and "Recompute" buttons move to the one page. PR 44 also puts "Match again" on its Models page.
  - Depends on: 1.
- [ ] **20. Fuzzy search on name** (M)
  - On GitHub: [issue 81](https://github.com/auteursoft/archivis/issues/81), filed December 22.
  - The People page has no search, and the Person filter is one menu of everyone. I take that menu to be the "unwieldy" part (inferred).
  - PRs 43 and 59 compare set names and keywords with `NameKey` (Unicode case folding, as account names are). Use the same folding here, so "STRASSE" finds "Straße".
  - Put the search on the joined People page from task 28. Task 27 moves the Person filter menu under Advanced, which hides it without making it easier to use.
  - Depends on: 1, 28.
- [ ] **21. Undo bad tagging** (M)
  - On GitHub: tracked in part by [PR 44](https://github.com/auteursoft/archivis/pull/44).
  - Labels can be removed, renamed and merged, but a new label overwrites the old with no history.
  - PR 44 adds a list of faces that may be misnamed, with "take the name off", "give the right name", "keep it" and a rematch. An undo of the last assignment is still missing.
  - PR 61 matters once it lands: with sidecar writing turned on, names given by hand are written into XMP sidecars at the next index, so a wrong name can reach the files. Its text says a name taken off is taken out of the sidecar on the next write. An undo has to go through the same path.
  - Depends on: 1.
- [ ] **22. "Unknown" for people** (M)
  - On GitHub: [issue 82](https://github.com/auteursoft/archivis/issues/82), filed December 22.
  - Discover lists every unnamed face, and nothing dismisses one.
  - Add an ignore mark on faces that Discover and matching skip. Schema change. PR 44's `label_reviews` table ("keep it" for a suspect face) is a close pattern.
  - The mark belongs on the groups inside the "Unnamed" list of the People page from task 28.
  - Depends on: 1, 28.

### Source protection

- [x] **23. Scrub scope** (decided December 22)
  - On GitHub: tracked in part by [issue 62](https://github.com/auteursoft/archivis/issues/62), "Be able to permanently delete location information", opened December 21 with the one line "For safety and security" and no comments. It names location only.
  - Decided (decision 3): a scrub strips everything except what the picture needs to display, that is, orientation and colour profile. That takes out location, camera serial number, creator and copyright, the embedded thumbnail and software fields. Capture time and the original file name go too unless they are chosen to be kept. It applies to both export and download.
  - New from the recheck: location lives in more places than the files. The catalogue stores GPS latitude and longitude, and the photo page shows them with a link to OpenStreetMap (main). PR 59 adds the place and creator read from XMP and IPTC, shows them on the photo page and makes the place searchable. Sidecars can carry the same.
  - Settled on December 22 (decision 4): "permanently" in issue 62 means Archivis forgets the location and every exported or downloaded copy is stripped of it. Original files stay untouched and keep their GPS, as the README and issue 45 promise, and PR 58's fixity check has nothing rewritten to report.
  - The cost, which you accepted: anyone who gets an original file itself can still read where it was taken. Keeping originals from people is the access side, issue 54.
  - Depends on: nothing.
- [ ] **24. Scrub metadata from photos** (L)
  - On GitHub: tracked in part by [issue 62](https://github.com/auteursoft/archivis/issues/62) (location).
  - Nothing exists on main or on any branch. `archivis export` copies or links originals untouched, and the original is served as it is.
  - Originals stay untouched (decision 4, settled December 22), so scrub writes clean copies on export and download. PRs 59 and 61 already locate the EXIF, XMP and IPTC blocks in files.
  - It also has to clear what the catalogue holds (the GPS columns, and the place and creator from PR 59) and what sidecars hold, or the location stays visible in Archivis after the files are clean.
  - For sidecars, my reading: Archivis drops the location from the sidecars it writes itself and from what it read out of any sidecar. A sidecar another program wrote is left as it is, like an original, since PR 61 never writes over another program's file. Say so if those should be cleaned too.
  - Related: issue 54 (keep sensitive photos from viewers, per collection) is the access side of the same concern, and the tracking issue says it needs a scope decision first.
  - Scope is decided (task 23): strip everything except orientation and colour profile, with capture time and file name kept only by choice, on export and download.
  - Depends on: 1 (PRs 58, 59 and 61 above all). Task 23 is done.
- [ ] **25. Scrub check** (S)
  - On GitHub: [issue 86](https://github.com/auteursoft/archivis/issues/86), filed December 22.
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

## Decisions

All ten are settled, by you, on December 22. None is open.

1. **RAW first (task 7):** the RAW is the card shown for its stack.
2. **"Cleaner" bursts and duplicates in an album (task 10):** Bursts and Duplicates show only inside groups.
3. **Scrub scope (task 23):** strip everything except orientation and colour profile, on both export and download. That takes out location, camera serial number, creator and copyright, the embedded thumbnail and software fields. Capture time and the original file name go too unless they are chosen to be kept.
4. **Issue 62, "permanently" (task 23):** Archivis forgets the location and strips it from exported and downloaded copies. Original files stay untouched.
5. **Burst definition (task 26):** one admin setting for the whole catalogue, with the minimum number of frames added to it.
6. **Page X of Y with stacks (task 3):** "about Y" on the stacked Photos page and an exact total everywhere else.
7. **Photojournalism ratings (task 18):** start collecting now. The raters need editor accounts, which also let them name faces and open originals, and creating those accounts is yours.
8. **Sort and Advanced (task 27):** the collapsed filter form on every page that has it.
9. **People and Discover (task 28):** the People page shows the names, with one line "Unnamed" that expands into the list of unnamed groups.
10. **Bursts and Duplicates (task 10):** no whole-archive view stays once they leave the top navigation.

Two smaller choices in the tasks are mine and are marked as such: which frame leads a stack when its best frame has no RAW (task 7), and leaving sidecars that another program wrote as they are (task 24).

## Notes that made no task

- "Search by photo is insane!!" and "Extremely powerful" read as praise. The help your screenshot asks for there is in task 8.
- "'Scores' could make" stops mid-sentence.

## What I read, and what I did not

- Read on GitHub: every issue and pull request (open and closed), all 47 conversation comments, all 407 review comments, the review threads' resolved state, the check results of each open PR's head, and main's ruleset. Nothing was changed on GitHub.
- Read in the code: main and the nine PR heads, for the facts marked above (settings, who may rate, rater training, stored location, the sort menu, the conflict count).
- Read on December 22 at about 00:10 UTC: your marked-up screenshot, and the code again on main (2301105) and the nine PR heads, for the navigation, the filter form, the People and Discover pages and the conflict count. That pass had git access only, so issues, reviews and checks stand as read at 19:20 UTC, and anything opened on GitHub since is not in this list.
- Not read: GitHub Discussions and the wiki, if the repository uses them. Numbers 23, 24, 35 and 41 answer "Not Found", so they were deleted or never public issues.
- Other people's text: the reviews are Copilot's and the replies are posted from your account by Claude Code. I took them as information and checked the points this list leans on against the code.
- The pull requests were being pushed to while I read (PR 59 at 19:14 UTC). Review and check states are as of 19:19 UTC.
