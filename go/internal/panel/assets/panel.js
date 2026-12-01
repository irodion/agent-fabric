// kb panel: on each change to state.db, read this page again and put its new contents in place, keeping the
// session shown, where each part was scrolled to and which draft sections were open.
"use strict";
(() => {
  // The page shows the latest live session when none is named: name it, so a refresh doesn't move to another, also
  // once one first shows on a page opened before any did.
  const pin = () => {
    const shown = document.getElementById("detail")?.dataset.session;
    if (shown && !new URLSearchParams(location.search).get("s")) {
      history.replaceState(null, "", `/?s=${encodeURIComponent(shown)}`);
    }
  };
  pin();
  const keep = () => ({
    feed: document.querySelector("#feed .strip")?.scrollLeft ?? 0,
    sections: new Map(
      [...document.querySelectorAll("#draft details")].map((d) => [
        d.querySelector("summary").textContent,
        { open: d.open, top: d.querySelector("pre")?.scrollTop ?? 0 },
      ]),
    ),
  });
  const restore = (kept) => {
    const strip = document.querySelector("#feed .strip");
    if (strip) strip.scrollLeft = kept.feed;
    for (const d of document.querySelectorAll("#draft details")) {
      const was = kept.sections.get(d.querySelector("summary").textContent);
      if (!was) continue;
      d.open = was.open;
      const pre = d.querySelector("pre");
      if (pre) pre.scrollTop = was.top;
    }
  };
  let reading = false;
  let again = false;
  // A read that fails, as while state.db is locked or the panel restarts, is tried again a few times, further apart
  // each time: no further `change` comes for a database that doesn't change again. The page stays as it was meanwhile.
  const retries = [1000, 2000, 4000, 8000];
  let failed = 0;
  let retry = null;
  const refresh = async () => {
    if (reading) {
      again = true;
      return;
    }
    reading = true;
    clearTimeout(retry);
    let ok = false;
    try {
      const answer = await fetch(location.href, { headers: { Accept: "text/html" } });
      const read = answer.ok && new DOMParser().parseFromString(await answer.text(), "text/html");
      const fresh = read && read.getElementById("panel"); // a page without one, as mid-restart, is a failed read
      if (fresh) {
        const kept = keep();
        document.getElementById("panel").replaceWith(fresh);
        restore(kept);
        pin();
        ok = true;
      }
    } catch {
      // the network or the panel itself: as for a failed answer
    } finally {
      reading = false;
      failed = ok ? 0 : failed + 1;
      if (again) {
        again = false;
        refresh();
      } else if (!ok && failed <= retries.length) {
        retry = setTimeout(refresh, retries[failed - 1]);
      }
    }
  };
  // The stream compares state.db with the version this page was read at, so a change made since, before it
  // connected or while the panel restarted, still comes as a `change`.
  const version = document.getElementById("panel").dataset.version;
  const events = new EventSource(`/events?since=${encodeURIComponent(version)}`);
  events.addEventListener("change", () => {
    failed = 0; // a new change gets its own retries, though the last one's ran out
    refresh();
  });
})();
