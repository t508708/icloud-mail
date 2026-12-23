// Apply per-tab appearance before the app stylesheet paints; all resources stay same-origin.
(function () {
  var preference = "";
  try {
    var sessionPref = sessionStorage.getItem("icloud-admin-theme-session");
    if (sessionPref === "light" || sessionPref === "dark") {
      preference = sessionPref;
    }
  } catch (_) {}
  if (!preference) {
    try { preference = localStorage.getItem("icloud-admin-theme") || "system"; } catch (_) { preference = "system"; }
    if (preference === "light" || preference === "dark") {
      try { sessionStorage.setItem("icloud-admin-theme-session", preference); } catch (_) {}
    }
  }
  var dark = preference === "dark" || (preference !== "light" && preference !== "dark" && window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches);
  var root = document.documentElement;
  root.classList.toggle("dark", dark);
  root.dataset.theme = dark ? "dark" : "light";
  root.style.colorScheme = dark ? "dark" : "light";
  root.style.backgroundColor = dark ? "#0b0f17" : "#edf2f9";
})();
