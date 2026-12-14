/* 主题初始化：在首屏渲染前设置 data-theme，避免深色/浅色闪烁。
   独立文件而不是内联脚本，是为了能启用严格的 CSP（script-src 'self'）。 */
(function () {
  "use strict";

  var THEME_KEY = "blog-theme";
  var theme = "dark";

  try {
    var saved = localStorage.getItem(THEME_KEY);
    if (saved === "light" || saved === "dark") {
      theme = saved;
    } else if (window.matchMedia && window.matchMedia("(prefers-color-scheme: light)").matches) {
      theme = "light";
    }
  } catch (e) {
    /* localStorage 不可用时保持默认深色 */
  }

  document.documentElement.setAttribute("data-theme", theme);
})();
