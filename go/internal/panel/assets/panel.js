// kb panel: on each change to state.db, read this page again and put its new contents in place.
"use strict";
(() => {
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
        const open = new Set([...document.querySelectorAll("#draft details:not([open]) summary")].map((s) => s.textContent));
        document.getElementById("panel").replaceWith(read.getElementById("panel"));
        // keep the draft sections the reader folded away folded
        for (const summary of document.querySelectorAll("#draft details summary")) {
          if (open.has(summary.textContent)) summary.parentElement.open = false;
        }
      }
    } finally {
      reading = false;
      if (again) {
        again = false;
        refresh();
      }
    }
  };
  new EventSource("/events").addEventListener("change", refresh);
})();
