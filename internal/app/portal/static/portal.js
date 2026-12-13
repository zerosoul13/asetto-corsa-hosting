// Copy buttons and open-state of <details> across the status refresh. The
// page works without this file; only the Copy buttons need it.
(function () {
  "use strict";

  function copyText(text) {
    if (navigator.clipboard && window.isSecureContext) {
      return navigator.clipboard.writeText(text);
    }
    var ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    document.body.appendChild(ta);
    ta.select();
    var ok = false;
    try { ok = document.execCommand("copy"); } finally { document.body.removeChild(ta); }
    return ok ? Promise.resolve() : Promise.reject(new Error("copy refused"));
  }

  document.addEventListener("click", function (ev) {
    var btn = ev.target.closest ? ev.target.closest("button[data-copy]") : null;
    if (!btn) { return; }
    var src = document.getElementById(btn.getAttribute("data-copy"));
    if (!src) { return; }
    if (!btn.hasAttribute("data-label")) { btn.setAttribute("data-label", btn.textContent); }
    var label = btn.getAttribute("data-label");
    clearTimeout(btn.resetTimer);
    var done;
    try {
      done = copyText("value" in src ? src.value : src.textContent).then(function () {
        btn.textContent = "Copied";
      });
    } catch (e) {
      done = Promise.reject(e);
    }
    done.catch(function () {
      btn.textContent = "Copy failed \u2014 select and copy";
    }).then(function () {
      btn.resetTimer = setTimeout(function () { btn.textContent = label; }, 1500);
    });
  });

  // The status block is re-rendered every few seconds; keep what the person
  // opened open. Open state is kept per details id (ids carry the server id),
  // so several cards polling at once cannot close each other. The invite
  // textarea is re-rendered with the block; a selection in it does not survive.
  var open = {};
  document.addEventListener("htmx:beforeSwap", function (ev) {
    var t = ev.detail && ev.detail.target;
    if (!t || !t.querySelectorAll) { return; }
    t.querySelectorAll("details[id]").forEach(function (d) { open[d.id] = d.open; });
  });
  document.addEventListener("htmx:afterSettle", function () {
    Object.keys(open).forEach(function (id) {
      var d = document.getElementById(id);
      if (d) { d.open = open[id]; }
    });
  });
})();
