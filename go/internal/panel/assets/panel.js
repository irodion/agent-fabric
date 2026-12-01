// kb panel: on each change to state.db, read this page again and put its new contents in place, keeping the
// session shown, where each part was scrolled to and which draft sections were open.
"use strict";
(() => {
  // The page shows the latest live session when none is named: name it, so a refresh doesn't move to another, also
  // once one first shows on a page opened before any did.
  // A dismiss's note (`kept`) is shown once: the next refresh reads the page without it.
  const pin = () => {
    const shown = document.getElementById("detail")?.dataset.session;
    const asked = new URLSearchParams(location.search);
    const s = asked.get("s") || shown;
    if (s && (s !== asked.get("s") || asked.has("kept"))) {
      history.replaceState(null, "", `/?s=${encodeURIComponent(s)}`);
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
  const refresh = async () => {
    if (reading) {
      again = true;
      return;
    }
    reading = true;
    try {
      const answer = await fetch(location.href, { headers: { Accept: "text/html" } });
      if (answer.ok) {
        const read = new DOMParser().parseFromString(await answer.text(), "text/html");
        const kept = keep();
        document.getElementById("panel").replaceWith(read.getElementById("panel"));
        restore(kept);
        pin();
      }
    } finally {
      reading = false;
      if (again) {
        again = false;
        refresh();
      }
    }
  };
  // The stream compares state.db with the version this page was read at, so a change made since, before it
  // connected or while the panel restarted, still comes as a `change`.
  const version = document.getElementById("panel").dataset.version;
  const events = new EventSource(`/events?since=${encodeURIComponent(version)}`);
  events.addEventListener("change", refresh);
})();
