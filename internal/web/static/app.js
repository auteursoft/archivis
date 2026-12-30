// archivis UI behaviour: face selection and people actions.
(function () {
  async function post(url, body) {
    const r = await fetch(url, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body || {}) });
    const j = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(j.error || r.statusText);
    return j;
  }
  function scopeOf(el) { return el.closest(".picker-scope") || document; }
  function selected(scope) {
    const ids = [...scope.querySelectorAll(".pick:checked")].map((c) => +c.value);
    const extra = scope.dataset && scope.dataset.include;
    if (extra) ids.push(+extra);
    return ids;
  }
  function status(scope, msg) {
    const s = scope.querySelector(".status") || document.querySelector(".status");
    if (s) s.textContent = msg;
  }

  document.addEventListener("click", async (e) => {
    const b = e.target.closest("[data-action]");
    if (!b) return;
    const scope = scopeOf(b);
    const act = b.dataset.action;
    try {
      if (act === "select-all" || act === "select-none") {
        scope.querySelectorAll(".pick").forEach((c) => (c.checked = act === "select-all"));
      } else if (act === "assign" || act === "confirm") {
        const name = act === "confirm" ? b.dataset.name : (scope.querySelector(".assign-name") || {}).value;
        const faces = selected(scope);
        if (!name || !name.trim()) return status(scope, "Type a name first.");
        if (!faces.length) return status(scope, "Select at least one face.");
        status(scope, "Saving…");
        const r = await post("/api/assign", { name: name.trim(), faces, match: true });
        if (r.auto_error) {
          // labels were saved; stay so the warning can be read
          status(scope, `Labelled ${r.assigned} face(s), but automatic matching failed: ${r.auto_error}`);
          return;
        }
        if (r.auto_later) {
          status(scope, `Labelled ${r.assigned} face(s). Not looked for others like it now: ${r.auto_later}.`);
          return;
        }
        status(scope, `Labelled ${r.assigned} face(s)` + (r.auto ? `, found ${r.auto} more automatically` : "") + ".");
        setTimeout(() => (location.href = "/person/" + r.person), 700);
      } else if (act === "unassign") {
        const faces = [...scope.querySelectorAll(".pick:checked")].map((c) => +c.value);
        if (!faces.length) return status(scope, "Select faces to unlabel.");
        await post("/api/unassign", { faces });
        location.reload();
      } else if (act === "rename") {
        const name = prompt("New name (an existing name merges the two people):");
        if (!name) return;
        const r = await post(`/api/person/${b.dataset.person}/rename`, { name });
        location.href = "/person/" + r.person;
      } else if (act === "delete-person") {
        if (!confirm("Delete this person? Their faces become unlabelled; photos are not touched.")) return;
        await post(`/api/person/${b.dataset.person}/delete`);
        location.href = "/people";
      } else if (act === "match") {
        status(document, "Matching…");
        const r = await post("/api/match");
        status(document, `Labelled ${r.auto} faces automatically.`);
        setTimeout(() => location.reload(), 800);
      }
    } catch (err) {
      status(scope, "Error: " + err.message);
    }
  });

  // aesthetic feedback on the photo page. With aesthetic profiles, a
  // judgement is for the taste chosen (.fb-profile): the verdict buttons
  // are about that taste's score, and the line under them says what was
  // said for it.
  document.querySelectorAll(".aesthetic-feedback").forEach((f) => {
    const taste = f.querySelector(".fb-profile");
    if (taste) {
      taste.addEventListener("change", () => {
        const o = taste.selectedOptions[0];
        const verdict = f.querySelector(".fb-verdict");
        if (verdict) {
          verdict.hidden = !o.dataset.score;
          verdict.querySelector(".fb-score").textContent = o.dataset.score || "";
        }
        f.querySelectorAll("[aria-pressed]").forEach((x) => x.removeAttribute("aria-pressed"));
        const said = f.querySelector(".fb-said");
        if (said) said.textContent = o.dataset.said ? `You said: ${o.dataset.said}. ` : "";
      });
    }
    f.addEventListener("click", async (e) => {
      const b = e.target.closest("[data-verdict],[data-rating]");
      if (!b) return;
      // What was saved is said where "You said" is. The rest of the line
      // stays, and so does that place: it says what was said for the next
      // taste chosen.
      const said = f.querySelector(".fb-said");
      const body = b.dataset.rating ? { rating: +b.dataset.rating } : { verdict: b.dataset.verdict };
      const chosen = taste && taste.selectedOptions[0]; // as it was when clicked
      if (taste) body.profile = taste.value;
      try {
        await post(`/api/photo/${f.dataset.photo}/aesthetic`, body);
        const what = b.dataset.rating ? `${b.dataset.rating} / 10` : b.textContent.toLowerCase();
        if (chosen) chosen.dataset.said = what;
        if (chosen && chosen !== taste.selectedOptions[0]) return; // another taste was chosen meanwhile: its line stands
        f.querySelectorAll("[aria-pressed]").forEach((x) => x.removeAttribute("aria-pressed"));
        b.setAttribute("aria-pressed", "true");
        said.textContent = "Saved: " + what + (chosen ? ` (${chosen.textContent})` : "") + ". ";
      } catch (err) {
        said.textContent = "Not saved: " + err.message + ". ";
      }
    });
  });

  // flags: each card's and the photo page's K / S / D buttons show, and set,
  // what you want done with the photo: keep it, move it to slow storage, or
  // delete it (your own flag; an admin's decides). Clicking the lit button
  // clears it. As with stars, the buttons wait until the page's flags are
  // looked up, and a click locks that photo's buttons until it is saved.
  const triage = [...document.querySelectorAll(".triage[data-flag]")];
  function showFlag(group, flag) {
    group.dataset.is = flag || "";
    group.querySelectorAll("button").forEach((b) => b.setAttribute("aria-pressed", b.dataset.set === flag ? "true" : "false"));
  }
  function lockFlag(group, on) {
    group.querySelectorAll("button").forEach((b) => (b.disabled = on));
  }
  async function setFlag(id, flag) {
    const same = triage.filter((g) => g.dataset.flag === id);
    if (same.some((g) => g.dataset.busy)) return;
    const was = same[0].dataset.is || "";
    same.forEach((g) => {
      g.dataset.busy = "1";
      g.dataset.toggled = "1";
      lockFlag(g, true);
      showFlag(g, flag); // at once; put back if not saved
    });
    try {
      await post(`/api/flag/${id}`, { flag });
      same.forEach((g) => (g.title = ""));
    } catch (err) {
      same.forEach((g) => {
        showFlag(g, was);
        g.title = "Not saved (" + err.message + "): try again";
      });
    } finally {
      same.forEach((g) => {
        delete g.dataset.busy;
        lockFlag(g, false);
      });
    }
  }
  if (triage.length) {
    triage.forEach((g) => lockFlag(g, true));
    const ids = [...new Set(triage.map((g) => g.dataset.flag))];
    const batches = [];
    for (let i = 0; i < ids.length; i += 500) {
      batches.push(
        fetch("/api/flags?ids=" + ids.slice(i, i + 500).join(",")).then((r) => {
          if (!r.ok) throw new Error(r.statusText);
          return r.json();
        })
      );
    }
    Promise.all(batches)
      .then((js) => {
        const flags = Object.assign({}, ...js.map((j) => j.flags || {}));
        triage.forEach((g) => {
          if (!g.dataset.toggled) showFlag(g, flags[g.dataset.flag] || "");
          lockFlag(g, false);
        });
      })
      .catch(() => triage.forEach((g) => (g.title = "Flags could not be loaded: reload the page to try again")));
    triage.forEach((g) =>
      g.addEventListener("click", (e) => {
        const b = e.target.closest("button[data-set]");
        if (!b) return;
        e.preventDefault();
        if (b.disabled) return;
        setFlag(g.dataset.flag, b.getAttribute("aria-pressed") === "true" ? "" : b.dataset.set);
      })
    );
    // on the photo page: k, s, d flag it, x clears (not while typing)
    const keyed = triage.find((g) => g.dataset.keys);
    if (keyed) {
      document.addEventListener("keydown", (e) => {
        if (e.ctrlKey || e.metaKey || e.altKey || e.target.closest("input, textarea, select, [contenteditable]")) return;
        const flag = { k: "keep", s: "slow", d: "delete", x: "" }[e.key];
        if (flag === undefined || keyed.querySelector("button:disabled")) return;
        e.preventDefault();
        setFlag(keyed.dataset.flag, flag);
      });
    }
  }

  // stars: each card's and the photo page's star shows, and toggles, whether
  // you starred the photo (your own list; see Starred). The buttons wait,
  // disabled, until the page's stars are looked up (in batches of what the
  // server answers at once), so a lookup can never undo a click.
  const starChunk = 500;
  const stars = [...document.querySelectorAll("[data-star]")];
  function showStar(b, on) {
    b.setAttribute("aria-pressed", on ? "true" : "false");
    b.title = on ? "Starred: click to unstar" : "Star";
  }
  if (stars.length) {
    stars.forEach((b) => (b.disabled = true));
    const ids = [...new Set(stars.map((b) => b.dataset.star))];
    const batches = [];
    for (let i = 0; i < ids.length; i += starChunk) {
      batches.push(
        fetch("/api/stars?ids=" + ids.slice(i, i + starChunk).join(",")).then((r) => {
          if (!r.ok) throw new Error(r.statusText);
          return r.json();
        })
      );
    }
    Promise.all(batches)
      .then((js) => {
        const on = new Set(js.flatMap((j) => j.starred || []).map(String));
        stars.forEach((b) => {
          if (!b.dataset.toggled) showStar(b, on.has(b.dataset.star));
          b.disabled = false;
        });
      })
      .catch(() =>
        stars.forEach((b) => {
          b.title = "Stars could not be loaded: reload the page to try again";
          b.setAttribute("aria-label", b.title);
        })
      );
  }
  // A click changes every star of that photo on the page (a card and the
  // photo page may both show it), and disables them until the server has
  // answered, so quick clicks cannot send opposite changes that land out of
  // order; if it fails, they go back and say so.
  stars.forEach((b) =>
    b.addEventListener("click", async (e) => {
      e.preventDefault();
      if (b.disabled) return;
      const same = stars.filter((x) => x.dataset.star === b.dataset.star);
      const on = b.getAttribute("aria-pressed") !== "true";
      same.forEach((x) => {
        x.dataset.toggled = "1";
        x.disabled = true;
        showStar(x, on); // at once; put back if not saved
      });
      try {
        await post(`/api/star/${b.dataset.star}`, { on });
      } catch (err) {
        same.forEach((x) => {
          showStar(x, !on);
          x.title = "Not saved (" + err.message + "): click to try again";
        });
      } finally {
        same.forEach((x) => (x.disabled = false));
      }
    })
  );

  // per-face naming on the photo page
  document.querySelectorAll(".inline-assign").forEach((f) =>
    f.addEventListener("submit", async (e) => {
      e.preventDefault();
      const name = f.querySelector("input").value.trim();
      if (!name) return;
      try {
        const r = await post("/api/assign", { name, faces: [+f.dataset.face], match: true });
        if (r.auto_error) alert(`Saved, but automatic matching failed: ${r.auto_error}`);
        if (r.auto_later) {
          f.append(" Saved. Others like it are looked for later: an index run, or another job, is going on.");
          setTimeout(() => location.reload(), 2000);
          return;
        }
        location.reload();
      } catch (err) {
        alert(err.message);
      }
    })
  );

  // help markers (beside Sort; for the badges on cards). Each is a
  // disclosure: a marker and the text it opens, which has links to follow.
  // The stylesheet shows the text on hover and on keyboard focus, so it
  // works without this script. Here a tap or click opens it too and a
  // second one closes it, as do Escape and a click elsewhere; the marker
  // says whether the text is open (aria-expanded); and closing it from the
  // keyboard leaves the focus on the marker (.shut keeps the text closed
  // while it has the focus).
  const helps = []; // each help's own way to say on its marker whether it is open
  document.querySelectorAll(".help").forEach((h) => {
    const mark = h.querySelector(".helpmark");
    if (!mark) return;
    const shown = () =>
      !h.classList.contains("shut") && (h.classList.contains("open") || h.matches(":hover") || h.matches(":focus-within"));
    const sync = () => mark.setAttribute("aria-expanded", shown() ? "true" : "false");
    const open = () => {
      h.classList.remove("shut");
      h.classList.add("open");
      sync();
    };
    // shut: closed though the pointer is over it or it has the focus, until
    // the pointer comes back or the focus leaves. The focus stays on (or
    // comes back to) the marker.
    const shut = () => {
      h.classList.remove("open");
      h.classList.add("shut");
      if (h.contains(document.activeElement) && document.activeElement !== mark) mark.focus();
      sync();
    };
    // a tap or click opens it and a second one closes it, also with the
    // pointer still over it (a touch screen keeps "hovering" after a tap)
    mark.addEventListener("click", () => {
      if (h.classList.contains("open")) shut();
      else open();
    });
    mark.addEventListener("keydown", (e) => {
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        if (shown()) shut();
        else open();
      }
    });
    h.addEventListener("keydown", (e) => {
      if (e.key === "Escape" && shown()) shut();
    });
    // coming back to it opens it again; what the stylesheet shows and
    // hides by itself is told on the marker once the move is over
    h.addEventListener("mouseenter", () => {
      h.classList.remove("shut");
      sync();
    });
    h.addEventListener("mouseleave", sync);
    h.addEventListener("focusin", sync);
    h.addEventListener("focusout", (e) => {
      if (!h.contains(e.relatedTarget)) {
        h.classList.remove("shut");
        if (e.relatedTarget) h.classList.remove("open"); // the focus went on to something else
      }
      setTimeout(sync, 0);
    });
    helps.push({ h, sync, shut });
    sync();
  });
  // a click elsewhere closes one that was opened. If the focus stays in it
  // (on its marker, or on a link of the text), it is shut until the focus
  // leaves, with the focus on the marker: never on a link that no longer
  // shows
  document.addEventListener("click", (e) => {
    helps.forEach(({ h, sync, shut }) => {
      if (h.contains(e.target)) return;
      if (h.contains(document.activeElement)) return shut();
      h.classList.remove("open");
      sync();
    });
  });
})();
