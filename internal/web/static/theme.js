// m17-web: the color theme. Loaded in <head> without defer, so the chosen
// theme is set before the page is drawn and it doesn't flash light first.
// Auto (no data-theme) follows the device; style.css does that part.
(function () {
	"use strict";
	var key = "m17-theme";
	var root = document.documentElement;

	function saved() {
		try { return localStorage.getItem(key) || "auto"; } catch (e) { return "auto"; }
	}
	function apply(theme) {
		if (theme === "light" || theme === "dark") root.setAttribute("data-theme", theme);
		else root.removeAttribute("data-theme");
	}
	apply(saved());

	document.addEventListener("DOMContentLoaded", function () {
		var select = document.querySelector("select.theme");
		if (!select) return;
		select.value = saved();
		select.addEventListener("change", function () {
			try { localStorage.setItem(key, select.value); } catch (e) { /* private mode: this page only */ }
			apply(select.value);
		});
	});
	// Another tab changed it
	window.addEventListener("storage", function (e) {
		if (e.key !== key) return;
		apply(e.newValue);
		var select = document.querySelector("select.theme");
		if (select) select.value = e.newValue || "auto";
	});
})();
