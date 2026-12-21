(function () {
  "use strict";
  // Clean up any legacy SSR cookie from earlier deployments.
  try {
    if (document.cookie && document.cookie.indexOf("amdl_demo_build=") !== -1) {
      var secure = location.protocol === "https:" ? "; Secure" : "";
      document.cookie = "amdl_demo_build=; Path=/; Max-Age=0; SameSite=Lax" + secure;
    }
  } catch (_) {}

  if (location.search) return;

  var latestId = "";
  var onboarding = "privacy";
  try {
    var el = document.getElementById("demo-state");
    if (el && el.textContent) {
      var state = JSON.parse(el.textContent);
      latestId = state && state.latestId ? String(state.latestId) : "";
      if (state && typeof state.onboarding === "string") onboarding = state.onboarding;
    }
  } catch (_) {}

  var lastId = "";
  var launchId = "";
  try {
    var raw = localStorage.getItem("amdl:demo:v1");
    if (raw) {
      var saved = JSON.parse(raw);
      if (saved && typeof saved.id === "string") lastId = saved.id;
    }
  } catch (_) {}
  try {
    launchId = sessionStorage.getItem("amdl:launch") || "";
  } catch (_) {}

  if (launchId || (latestId && lastId && lastId === latestId)) {
    document.documentElement.dataset.demoBoot = "auto";
  } else if (latestId && lastId && lastId !== latestId && onboarding === "privacy") {
    document.documentElement.dataset.demoBoot = "update";
  }
})();
