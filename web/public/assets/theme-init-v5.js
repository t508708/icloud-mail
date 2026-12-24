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
  root.style.backgroundColor = dark ? "#161f3b" : "#bdd5f0";

  // Apply 3-tier glass intensity preference synchronously before first paint to prevent FOUC.
  var intensity = "tinted";
  try {
    var storedIntensity = window.localStorage.getItem("icloud-admin-glass-intensity");
    if (storedIntensity === "clear" || storedIntensity === "tinted" || storedIntensity === "solid") {
      intensity = storedIntensity;
    }
  } catch (_) {}
  root.dataset.lgIntensity = intensity;

  // Apply desktop scale preference synchronously before first paint to prevent layout shift.
  var densityPref = "auto";
  var legacyDensityMap = { compact: "75", standard: "85", comfortable: "100" };
  try {
    var storedDensity = localStorage.getItem("icloud-admin-density");
    if (storedDensity === "auto" || storedDensity === "65" || storedDensity === "75" || storedDensity === "85" || storedDensity === "100") {
      densityPref = storedDensity;
    } else if (storedDensity && legacyDensityMap[storedDensity]) {
      densityPref = legacyDensityMap[storedDensity];
    }
  } catch (_) {}
  var vw = window.innerWidth || 0;
  var vh = window.innerHeight || 0;
  var resolvedDensity = densityPref === "auto"
    ? (vw < 901 ? "100" : ((vw <= 1920 || vh <= 860) ? "75" : "85"))
    : densityPref;
  root.dataset.uiDensity = densityPref;
  root.dataset.uiDensityResolved = resolvedDensity;
})();
