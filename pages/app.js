// The Log a trip form: fill today's date in the person's own time zone, and show what the
// miles come to at the firm's rate while they type. The page shows the same amount again
// before an expense is saved, worked out by the module, not by this script.
(function () {
  var today = document.querySelector("input[data-today]");
  if (today && !today.value) {
    var d = new Date();
    var pad = function (n) { return (n < 10 ? "0" : "") + n; };
    today.value = d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate());
  }
  var form = document.getElementById("trip-form");
  var miles = document.querySelector("input[data-miles]");
  var out = document.querySelector("[data-amount]");
  if (!form || !miles || !out) return;
  var rate = form.getAttribute("data-rate-mills");
  function show() {
    var m = /^([0-9]{1,6})(?:\.([0-9]{1,2}))?$/.exec(miles.value.trim());
    if (!rate) { out.textContent = ""; return; }
    if (!m) { out.textContent = ""; return; }
    var hundredths = parseInt(m[1], 10) * 100 + parseInt(((m[2] || "") + "00").slice(0, 2), 10);
    // Hundredths of a mile times mills is a thousandth of a cent; round half up.
    var cents = Math.floor((hundredths * parseInt(rate, 10) + 500) / 1000);
    var dollars = Math.floor(cents / 100).toLocaleString("en-US");
    out.textContent = "Comes to $" + dollars + "." + ("0" + (cents % 100)).slice(-2) + " at the firm's rate.";
  }
  miles.addEventListener("input", show);
  show();
})();

// A context token lasts a few minutes, and a person can spend longer than that on a
// form. The page asks the core frame for a fresh token (togavsu:context.refresh) every
// minute and whenever the page comes back into view, and writes it into every form's
// context field and every link, so a form left open still submits. Nothing waits on
// the answer: an unanswered request leaves the page as it was.
(function () {
  if (window.parent === window) return;
  var seq = 0;
  var asked = {};
  function apply(token) {
    var fields = document.querySelectorAll("input[name=context]");
    for (var i = 0; i < fields.length; i++) fields[i].value = token;
    // The layout forms' way back carries the token too: after a change the frame goes
    // there, so it must name the fresh token, not the one the page opened with.
    var backs = document.querySelectorAll("input[name=back]");
    for (var k = 0; k < backs.length; k++) {
      var b = new URL(backs[k].value, "http://frame.invalid");
      if (!b.searchParams.has("context")) continue;
      b.searchParams.set("context", token);
      backs[k].value = b.pathname + b.search + b.hash;
    }
    var links = document.querySelectorAll("a[href*='context=']");
    for (var j = 0; j < links.length; j++) {
      var href = links[j].getAttribute("href");
      var u = new URL(href, "http://frame.invalid");
      if (!u.searchParams.has("context")) continue;
      u.searchParams.set("context", token);
      links[j].setAttribute("href", u.pathname + u.search + u.hash);
    }
  }
  function refresh() {
    seq++;
    var id = "mileage-log-" + seq;
    asked[id] = true;
    window.parent.postMessage({ type: "togavsu:context.refresh", request_id: id }, "*");
  }
  window.addEventListener("message", function (ev) {
    var d = ev.data;
    if (ev.source !== window.parent || !d || typeof d !== "object" || !asked[d.request_id]) return;
    delete asked[d.request_id];
    if (d.type === "togavsu:context.token" && typeof d.token === "string" && d.token !== "") apply(d.token);
  });
  setInterval(refresh, 60 * 1000);
  document.addEventListener("visibilitychange", function () {
    if (document.visibilityState === "visible") refresh();
  });
  window.addEventListener("focus", refresh);
})();
