// Applies the saved theme before the page paints, so there is no flash.
try {
  const t = localStorage.getItem("leftoff-theme");
  if (t === "light" || t === "dark") document.documentElement.dataset.theme = t;
} catch (_) { /* storage blocked: the dark default applies */ }
