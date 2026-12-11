(function () {
  "use strict";
  var key = "meb-theme";
  var stored = null;
  try { stored = localStorage.getItem(key); } catch (e) { stored = null; }
  var preferred = window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  var theme = stored === "dark" || stored === "light" ? stored : preferred;
  document.documentElement.setAttribute("data-theme", theme);

  function update(button) {
    var dark = document.documentElement.getAttribute("data-theme") === "dark";
    var label = button.querySelector("[data-theme-label]");
    if (label) { label.textContent = dark ? "Light" : "Dark"; }
    button.setAttribute("aria-label", dark ? "Switch to light theme" : "Switch to dark theme");
  }

  document.addEventListener("DOMContentLoaded", function () {
    var buttons = document.querySelectorAll("[data-theme-toggle]");
    Array.prototype.forEach.call(buttons, function (button) {
      button.hidden = false;
      update(button);
      button.addEventListener("click", function () {
        var next = document.documentElement.getAttribute("data-theme") === "dark" ? "light" : "dark";
        document.documentElement.setAttribute("data-theme", next);
        try { localStorage.setItem(key, next); } catch (e) { /* storage can be blocked */ }
        update(button);
      });
    });
  });
})();
