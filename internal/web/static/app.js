(function () {
  "use strict";

  function statusLine(text, tone) {
    var el = document.getElementById("copy-status");
    if (!el) { return; }
    el.textContent = text;
    if (tone) { el.setAttribute("data-tone", tone); }
  }

  function copyText(text) {
    if (navigator.clipboard && window.isSecureContext) {
      return navigator.clipboard.writeText(text);
    }
    return new Promise(function (resolve, reject) {
      var area = document.createElement("textarea");
      area.value = text;
      area.setAttribute("readonly", "readonly");
      area.style.position = "fixed";
      area.style.opacity = "0";
      document.body.appendChild(area);
      area.select();
      var ok = false;
      try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
      document.body.removeChild(area);
      if (ok) { resolve(); } else { reject(new Error("copy failed")); }
    });
  }

  function setupCopyButtons() {
    var buttons = document.querySelectorAll("[data-copy]");
    Array.prototype.forEach.call(buttons, function (button) {
      button.hidden = false;
      button.addEventListener("click", function () {
        var target = document.getElementById(button.getAttribute("data-copy"));
        if (!target) { return; }
        var text = target.textContent.trim();
        copyText(text).then(function () {
          var old = button.textContent;
          button.textContent = "Copied";
          statusLine("Copied to clipboard.", "success");
          window.setTimeout(function () { button.textContent = old; }, 1800);
        }).catch(function () {
          button.textContent = "Select";
          statusLine("Copy failed. Select the value and copy it manually.", "error");
        });
      });
    });
  }

  function setupTestButtons() {
    var buttons = document.querySelectorAll("[data-test-connection]");
    Array.prototype.forEach.call(buttons, function (button) {
      button.hidden = false;
      button.addEventListener("click", function () {
        var endpoint = button.getAttribute("data-test-endpoint");
        var form = button.closest("form");
        var result = document.querySelector("[data-test-result]");
        if (!endpoint || !form || !result) { return; }
        var urlField = form.querySelector('[name="miniflux_url"]');
        var keyField = form.querySelector('[name="api_key"]');
        var body = new URLSearchParams();
        body.set("miniflux_url", urlField ? urlField.value : "");
        body.set("api_key", keyField ? keyField.value : "");
        var old = button.textContent;
        button.disabled = true;
        button.setAttribute("aria-busy", "true");
        button.textContent = "Testing...";
        result.textContent = "";
        result.removeAttribute("data-tone");
        fetch(endpoint, {
          method: "POST",
          credentials: "same-origin",
          headers: {
            "Content-Type": "application/x-www-form-urlencoded;charset=UTF-8",
            "Accept": "application/json"
          },
          body: body.toString()
        }).then(function (response) {
          return response.json().then(function (payload) {
            return { ok: response.ok, payload: payload };
          }).catch(function () {
            return { ok: false, payload: { message: "The bridge returned an unexpected response." } };
          });
        }).then(function (res) {
          var payload = res.payload || {};
          var good = res.ok && payload.ok;
          result.textContent = payload.message || (good ? "Connected." : "Could not connect.");
          result.setAttribute("data-tone", good ? "success" : "error");
        }).catch(function () {
          result.textContent = "Could not reach the bridge.";
          result.setAttribute("data-tone", "error");
        }).then(function () {
          button.disabled = false;
          button.removeAttribute("aria-busy");
          button.textContent = old;
        });
      });
    });
  }

  function setupLocalOnly() {
    var check = document.querySelector("[data-local-only]");
    if (!check) { return; }
    var fields = document.querySelectorAll("[data-password-field]");
    function apply() {
      Array.prototype.forEach.call(fields, function (field) {
        field.disabled = check.checked;
        field.required = !check.checked;
      });
    }
    check.addEventListener("change", apply);
    apply();
  }

  function setupAutosave() {
    var form = document.querySelector("[data-autosave]");
    if (!form) { return; }
    var status = form.querySelector("[data-save-status]");
    var inFlight = false;
    var queued = false;
    function setStatus(text, tone) {
      if (!status) { return; }
      status.textContent = text;
      if (tone) { status.setAttribute("data-tone", tone); } else { status.removeAttribute("data-tone"); }
    }
    function save() {
      if (inFlight) { queued = true; return; }
      inFlight = true;
      setStatus("Saving...", null);
      fetch(form.action, {
        method: "POST",
        credentials: "same-origin",
        headers: { "Accept": "application/json" },
        body: new FormData(form)
      }).then(function (response) {
        return response.json().then(function (payload) {
          return { ok: response.ok && payload.ok, message: payload.message || payload.error };
        }).catch(function () {
          return { ok: false, message: "The bridge returned an unexpected response." };
        });
      }).then(function (res) {
        if (res.ok) {
          var time = new Date().toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
          setStatus("Saved at " + time, "success");
        } else {
          setStatus(res.message || "Not saved. Use the Save button and check Connection.", "error");
        }
      }).catch(function () {
        setStatus("Not saved. Check your connection, then use the Save button.", "error");
      }).then(function () {
        inFlight = false;
        if (queued) { queued = false; save(); }
      });
    }
    form.addEventListener("change", function (event) {
      if (event.target && event.target.matches('input[type="checkbox"]')) { save(); }
    });
  }

  function setupCopyBoth() {
    var buttons = document.querySelectorAll("[data-copy-both]");
    Array.prototype.forEach.call(buttons, function (button) {
      button.hidden = false;
      button.addEventListener("click", function () {
        var urlEl = document.getElementById("copy-bridge-url");
        var tokenEl = document.getElementById("copy-token");
        if (!urlEl || !tokenEl) { return; }
        var text = "Bridge URL: " + urlEl.textContent.trim() + "\nBridge token: " + tokenEl.textContent.trim();
        copyText(text).then(function () {
          var old = button.textContent;
          button.textContent = "Copied both";
          statusLine("Bridge URL and token copied.", "success");
          window.setTimeout(function () { button.textContent = old; }, 1800);
        }).catch(function () {
          statusLine("Copy failed. Copy each value separately.", "error");
        });
      });
    });
  }

  function setupFeedSearch() {
    var wrap = document.querySelector("[data-feed-search-wrap]");
    var input = document.querySelector("[data-feed-search]");
    if (!wrap || !input) { return; }
    wrap.hidden = false;
    input.addEventListener("input", function () {
      var q = input.value.trim().toLowerCase();
      document.querySelectorAll("[data-feed-group]").forEach(function (group) {
        var anyVisible = false;
        group.querySelectorAll("[data-feed-card]").forEach(function (card) {
          var hay = (card.getAttribute("data-search") || "").toLowerCase();
          var show = q === "" || hay.indexOf(q) !== -1;
          card.classList.toggle("is-hidden", !show);
          if (show) { anyVisible = true; }
        });
        group.classList.toggle("is-hidden", !anyVisible);
      });
    });
  }

  function setupBusyForms() {
    var forms = document.querySelectorAll("form");
    Array.prototype.forEach.call(forms, function (form) {
      form.addEventListener("submit", function (event) {
        var button = form.querySelector("[data-busy]");
        if (!button) { return; }
        if (form.getAttribute("data-busy") === "1") {
          event.preventDefault();
          return;
        }
        form.setAttribute("data-busy", "1");
        button.setAttribute("aria-busy", "true");
        button.textContent = button.getAttribute("data-busy");
        window.setTimeout(function () {
          form.removeAttribute("data-busy");
          button.removeAttribute("aria-busy");
        }, 15000);
      });
    });
  }

  document.addEventListener("DOMContentLoaded", function () {
    setupCopyButtons();
    setupCopyBoth();
    setupFeedSearch();
    setupTestButtons();
    setupLocalOnly();
    setupAutosave();
    setupBusyForms();
  });
})();
